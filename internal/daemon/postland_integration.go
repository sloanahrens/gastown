package daemon

import (
	"context"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/landworker"
)

// postLandIntegrationAPI is the Forgejo read the integration runner makes: the
// landed commit's combined status, and the log of its newest integration run.
type postLandIntegrationAPI interface {
	postLandStatusClient
	postLandIntegrationLogAPI
}

// postLandIntegrationItemPrefix heads the landed-integration items' keys and
// summaries, so they never collide with the post-land command's.
const postLandIntegrationItemPrefix = "post-land-integration"

// postLandIntegrationRunnerSet holds each rig's landed-integration runner, the
// checkout its settings file lives in, and the Forgejo client its landing built.
// It is a set of its own, never postLandRunners, so the update job's roll never
// reads this check. The runners and paths are for the attention
// items of gt-qnn5lq and gt-841c96 to read.
type postLandIntegrationRunnerSet struct {
	postLandRunnerSet
	mu        sync.Mutex
	clients   map[string]postLandIntegrationAPI
	schedules map[string]*postLandSchedule
}

// setSchedule records the rig's scheduled-run watcher; the attention items read its snapshot.
func (s *postLandIntegrationRunnerSet) setSchedule(rig string, j *postLandSchedule) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.schedules == nil {
		s.schedules = map[string]*postLandSchedule{}
	}
	s.schedules[rig] = j
}

// schedule returns the rig's scheduled-run watcher, nil when none was built.
func (s *postLandIntegrationRunnerSet) schedule(rig string) *postLandSchedule {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.schedules[rig]
}

// setClient records the rig's Forgejo client; newForgejoLanding calls it before
// a worker exists.
func (s *postLandIntegrationRunnerSet) setClient(rig string, c postLandIntegrationAPI) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clients == nil {
		s.clients = map[string]postLandIntegrationAPI{}
	}
	s.clients[rig] = c
}

// client returns the rig's Forgejo client, nil when none was recorded.
func (s *postLandIntegrationRunnerSet) client(rig string) postLandIntegrationAPI {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clients[rig]
}

// newRigPostLandIntegrationRunner builds the rig's landed-integration runner and
// registers it with its settings path, so a named status context switches the
// check on and gt-841c96 can tell an unreadable file from no status.
func (d *Daemon) newRigPostLandIntegrationRunner(rigName, rigPath string, api postLandIntegrationAPI, owner, repo string,
	beads landworker.RedMainBeads, timeout time.Duration, isAncestor func(ancestor, descendant string) (bool, error)) *landworker.PostLandRunner {
	r := newPostLandIntegrationRunner(rigName, rigPath, d.config.TownRoot, api, owner, repo, beads, timeout, d.logger.Printf, isAncestor)
	r.IsAncestor = isAncestor
	d.postLandIntegrationRunners.set(rigName, r)
	d.postLandIntegrationRunners.setSettingsPath(rigName, rigPath)
	return r
}

// newPostLandIntegrationRunner assembles a rig's landed-integration runner: a
// per-commit check whose verdict is the landed commit's status in the context
// merge_queue.post_land_integration_status_context names. Because each landing
// is tested alone, PerCommit keeps its verdict from being covered or dropped by
// another commit's, except a skipped entry for a commit the newer one contains.
// On red it files the run's findings as beads and on green it
// closes the beads of the tests the run showed pass; neither reverts. It reads
// the rig's own settings and stores its pending verdicts in the integration
// state file, so this check never shares the post-land command's state. A green
// closes a bead only when isAncestor says its red commit is one the passing
// commit contains.
func newPostLandIntegrationRunner(rigName, rigPath, townRoot string, api postLandIntegrationAPI, owner, repo string,
	beads landworker.RedMainBeads, timeout time.Duration, logf func(string, ...any),
	isAncestor func(ancestor, descendant string) (bool, error)) *landworker.PostLandRunner {
	red := &landworker.IntegrationRed{
		Rig:        rigName,
		Beads:      beads,
		Log:        postLandIntegrationLog(api, owner, repo),
		Logf:       logf,
		IsAncestor: isAncestor,
	}
	return &landworker.PostLandRunner{
		Rig: rigName,
		// "" leaves command mode off: this check is always the named status.
		Command:       func() string { return "" },
		StatusContext: postLandIntegrationStatusContextFunc(rigName, rigPath, logf),
		Status: func(ctx context.Context, pl landworker.PostLand) (*forgejo.CombinedStatus, error) {
			return api.CombinedStatus(ctx, owner, repo, pl.Commit)
		},
		State:     fileMainState{path: PostLandIntegrationStatePath(townRoot, rigName)},
		PerCommit: true,
		Timeout:   timeout,
		Beads:     beads,
		Logf:      logf,
		OnRed:     red.Red,
		OnGreen:   red.Green,
	}
}
