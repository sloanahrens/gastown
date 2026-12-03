package cmd

import (
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// A seat whose record names no active_mr adds no reason and sets no ActiveMR;
// the field is not one a record holds, even with an open MR bead present
// (gt-ckbj4y).
func TestPolecatSafetyActiveMRIgnored(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	fake := mrlessBeads{beadsfake.New()}
	seatrecord.Write(t, town, "gastown", "slate", seatrecord.Fields{AgentState: "done", CleanupStatus: "clean"})
	fake.Seed(beads.Issue{ID: "gt-mr1", Status: "open"})
	env := sandboxSeatEnv{probe: func(string, string) (polecat.LiveGitState, bool) { return polecat.LiveGitState{}, false }}
	get := func(string) (*polecat.Polecat, error) { return &polecat.Polecat{Name: "slate"}, nil }

	result := checkPolecatSafetyWith("gastown", "slate", r, get, fake, env)

	if result.Blocked || result.ActiveMR != "" {
		t.Errorf("blocked = %v reasons = %q ActiveMR = %q, want no refusal and no ActiveMR", result.Blocked, result.Reasons, result.ActiveMR)
	}
}
