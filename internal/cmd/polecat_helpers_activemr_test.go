package cmd

import (
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

// An active_mr on the agent bead adds no reason and sets no ActiveMR, even when
// the MR it names is open (gt-ckbj4y).
func TestPolecatSafetyActiveMRIgnored(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	fake := mrlessBeads{beadsfake.New()}
	agentID := polecatBeadIDForRig(r, "gastown", "slate")
	fields := &beads.AgentFields{RoleType: "polecat", Rig: "gastown", AgentState: string(beads.AgentStateIdle), CleanupStatus: string(polecat.CleanupClean), ActiveMR: "gt-mr1"}
	if _, err := fake.Create(beads.CreateOptions{ID: agentID, Title: agentID, Labels: []string{"gt:agent"}, Priority: -1, Description: beads.FormatAgentDescription(agentID, fields)}); err != nil {
		t.Fatal(err)
	}
	fake.Seed(beads.Issue{ID: "gt-mr1", Status: "open"})
	env := sandboxSeatEnv{probe: func(string, string) (polecat.LiveGitState, bool) { return polecat.LiveGitState{}, false }}
	get := func(string) (*polecat.Polecat, error) { return &polecat.Polecat{Name: "slate"}, nil }

	result := checkPolecatSafetyWith("gastown", "slate", r, get, fake, env)

	if result.Blocked || result.ActiveMR != "" {
		t.Errorf("blocked = %v reasons = %q ActiveMR = %q, want no refusal and no ActiveMR", result.Blocked, result.Reasons, result.ActiveMR)
	}
}
