package daemon

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/landworker"
)

// TestPostLandIntegrationRunnerCarriesItsAncestryReader: the rig builder
// wires the passed ancestry reader as the runner's IsAncestor, so a skipped
// entry can be covered by a newer green commit (gt-ziilat).
func TestPostLandIntegrationRunnerCarriesItsAncestryReader(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}}
	isAncestor := func(ancestor, descendant string) (bool, error) {
		return ancestor == "older" && descendant == "newer", nil
	}
	r := d.newRigPostLandIntegrationRunner("gastown", t.TempDir(), nil, "gt", "gastown", nil, time.Minute, isAncestor)
	if r.IsAncestor == nil || reflect.ValueOf(r.IsAncestor).Pointer() != reflect.ValueOf(isAncestor).Pointer() {
		t.Fatalf("runner IsAncestor = %v, want the passed reader", r.IsAncestor != nil)
	}
	if ok, err := r.IsAncestor("older", "newer"); err != nil || !ok {
		t.Fatalf("runner IsAncestor(older, newer) = %v, %v, want true", ok, err)
	}
	if got := d.postLandIntegrationRunners.get("gastown"); got != r {
		t.Errorf("the integration set holds %p, want the built runner %p", got, r)
	}
}

// TestPostLandIntegrationWireWorkerCarriesItsRunner drives the production
// construction: a built worker carries the integration runner its set holds, with
// the rig's settings path and status context, and a roll still reads post-land.
func TestPostLandIntegrationWireWorkerCarriesItsRunner(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rigPath := promoteRigConfig(t, townRoot, "gastown", filepath.Join(t.TempDir(), "promote-gastown.key"))
	writeRigsJSON(t, townRoot, []string{"gastown"})
	postLandIntegrationSettingsTestWrite(t, rigPath, `{"type":"rig-settings","version":1,"merge_queue":{"post_land_integration_status_context":"ci / integration (push)"}}`)
	d := newForgejoPromoteDaemon(t, townRoot, "")

	w, err := d.newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	if w.PostLandIntegration == nil {
		t.Fatal("the built worker carries no landed-integration runner; naming the status would switch nothing on")
	}
	if got := d.postLandIntegrationRunners.get("gastown"); got != w.PostLandIntegration {
		t.Errorf("the integration set holds %p, want the worker's runner %p", got, w.PostLandIntegration)
	}
	if got := d.postLandIntegrationRunners.settingsPath("gastown"); got != rigPath {
		t.Errorf("the integration set's settings path = %q, want the rig checkout %q", got, rigPath)
	}
	if got := w.PostLandIntegration.StatusContext(); got != "ci / integration (push)" {
		t.Errorf("the integration runner's status context = %q, want the rig's post_land_integration_status_context", got)
	}
	if d.postLandRunners.get("gastown") != w.PostLand {
		t.Error("the update job's verdict read no longer answers the worker's post-land runner")
	}
	if d.postLandRunners.get("gastown") == w.PostLandIntegration {
		t.Error("the integration runner is in postLandRunners, so a roll would read this check as main's verdict")
	}
}

// TestPostLandIntegrationRunnerEmptyContextRecordsNoVerdict: with no status
// context configured, the assembled runner decides nothing. The nil API and
// beads are never read; a read would panic, which is also a failure.
func TestPostLandIntegrationRunnerEmptyContextRecordsNoVerdict(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	r := newPostLandIntegrationRunner("gastown", t.TempDir(), townRoot, nil, "gt", "gastown", nil, time.Minute, func(string, ...any) {}, nil)
	r.Trigger(context.Background(), landworker.PostLand{BeadID: "gt-abc", Commit: "c0ffee"})
	r.PollPending(context.Background())
	state, err := fileMainState{path: PostLandIntegrationStatePath(townRoot, "gastown")}.Load()
	if err != nil {
		t.Fatalf("loading the integration state: %v", err)
	}
	if len(state.PostLandPending) != 0 || state.LastRun != "" || state.LastGreen != "" {
		t.Fatalf("the runner recorded a verdict with no context set: pending %d, last run %q, last green %q",
			len(state.PostLandPending), state.LastRun, state.LastGreen)
	}
}

// seedRedBead files the open red bead for pkg TestBoom, red at commit.
func seedRedBead(t *testing.T, bd landworker.RedMainBeads, commit string) {
	t.Helper()
	is, err := bd.Create(beads.CreateOptions{Title: "post-land integration red: gastown example.com/beads/pkg TestBoom", Labels: []string{landworker.LabelPostLandIntegrationRed}, Priority: 1})
	if err != nil {
		t.Fatalf("seeding the red bead: %v", err)
	}
	if err := bd.Update(is.ID, beads.UpdateOptions{SetMetadata: []string{"red_commit=" + commit}}); err != nil {
		t.Fatalf("seeding its red commit: %v", err)
	}
}

// TestPostLandGreenKeepsARedBeadAtANewerCommit: a green run whose commit does not
// contain the bead's red commit keeps the bead open, through the push runner's
// green and through the scheduled watcher; a commit that contains it closes it.
func TestPostLandGreenKeepsARedBeadAtANewerCommit(t *testing.T) {
	t.Parallel()
	const pass = "landed-test: PASS example.com/beads/pkg TestBoom\n"
	for _, tc := range []struct {
		name     string
		contains bool
		open     int
	}{{"red commit not contained stays open", false, 1}, {"red commit contained closes", true, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			isAncestor := func(a, d string) (bool, error) { return tc.contains && a == "red1" && d == "c0ffee", nil }
			bd := &scheduleBeads{Fake: beadsfake.New()}
			seedRedBead(t, bd, "red1")
			api := &scheduleTestAPI{runs: []forgejo.ActionRun{scheduleRun(20, forgejo.RunStatusSuccess, "")}, log: pass}
			r := newPostLandIntegrationRunner("gastown", t.TempDir(), t.TempDir(), api, "gt", "gastown", bd, time.Minute, discardLogger.Printf, isAncestor)
			r.OnGreen(context.Background(), "integration", landworker.PostLand{Commit: "c0ffee"}, landworker.PostLandResult{})
			if open := openRedBeads(t, bd); open != tc.open {
				t.Fatalf("push runner: %d open red beads, want %d", open, tc.open)
			}
			sb := &scheduleBeads{Fake: beadsfake.New()}
			seedRedBead(t, sb, "red1")
			now := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
			j := scheduleTestJudge(t, sb, &now)
			j.isAncestor = isAncestor
			j.poll(context.Background(), &scheduleTestAPI{runs: []forgejo.ActionRun{scheduleRun(10, forgejo.RunStatusSuccess, "schedule")}, log: pass})
			if open := openRedBeads(t, sb); open != tc.open {
				t.Fatalf("scheduled watcher: %d open red beads, want %d", open, tc.open)
			}
		})
	}
}
