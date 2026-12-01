package daemon

import (
	"context"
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

// newPostLandIntegrationRunner assembles a rig's landed-integration runner: a
// per-commit check whose verdict is the landed commit's status in the context
// merge_queue.post_land_integration_status_context names. Because each landing
// is tested alone, PerCommit keeps its verdict from being covered or dropped by
// another commit's. On red it files the run's findings as beads and on green it
// closes the beads of the tests the run showed pass; neither reverts. It reads
// the rig's own settings and stores its pending verdicts in the integration
// state file, so this check never shares the post-land command's state.
func newPostLandIntegrationRunner(rigName, rigPath, townRoot string, api postLandIntegrationAPI, owner, repo string,
	beads landworker.RedMainBeads, timeout time.Duration, logf func(string, ...any)) *landworker.PostLandRunner {
	red := &landworker.IntegrationRed{
		Rig:   rigName,
		Beads: beads,
		Log:   postLandIntegrationLog(api, owner, repo),
		Logf:  logf,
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
