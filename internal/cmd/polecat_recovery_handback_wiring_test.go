package cmd

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// A starting seat carries its hook_bead from spawn until its sling claim, so an
// open, unassigned bead under it is not a handback: check-recovery keeps the
// hook-still-set blocker the nuke gate reads (gt-srtykn). The paused state that
// marks a handback is one a seat record cannot hold, so that branch is pinned
// where the state is a plain string instead: TestRecoveryHookHandedBack.
func TestCheckRecoveryHandedBackHook(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := rigWithBareRepo(t, town)
	db := mrlessBeads{beadsfake.New()}
	branch := "polecat/ember/gt-work+x"
	writeSeatFacts(t, town, "gastown", "ember", branch, seatrecord.Fields{
		AgentState: "working", HookBead: "gt-work", CleanupStatus: string(polecat.CleanupClean),
	})
	// The hooked bead is open and assigned to no one: the queue took it back,
	// which is the state a spawn record leaves too.
	if _, err := db.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
		t.Fatal(err)
	}
	p := &polecat.Polecat{
		Name: "ember", State: polecat.StateIdle, Branch: branch,
		ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown"),
	}
	env := sandboxSeatEnv{
		probe: func(string, string) (polecat.LiveGitState, bool) {
			return polecat.SandboxSeatGitState(branch, false, nil, "gt-ember"), true
		},
		hostGitState: gatewayOnlySeat,
		remoteBranch: func(_, _ string) (bool, error) { return true, nil },
	}

	status := checkRecoveryForPolecatWith(env, db, nil, r, "gastown", "ember", p, false)

	if !strings.Contains(strings.Join(status.Blockers, "\n"), "has work on hook (gt-work)") {
		t.Errorf("a starting seat lost its hook-still-set blocker (verdict %s blockers %v)", status.Verdict, status.Blockers)
	}
}
