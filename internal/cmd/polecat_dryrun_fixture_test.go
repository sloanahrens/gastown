package cmd

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/polecat"
)

// TestDryRunFixture pins the fixture's contract for the dry-run Hook line: an
// agent bead at the id the display computes, naming a hooked bead, and that
// bead open.
func TestDryRunFixture(t *testing.T) {
	t.Parallel()
	target := dryRunVerdictTarget(t)
	reads, hookedBeadID := dryRunHookReads(t, target)

	_, fields, err := beads.GetAgentBead(reads.bd, polecatBeadIDForRig(target.r, target.rigName, target.polecatName))
	if err != nil {
		t.Fatalf("GetAgentBead at the display's agent bead id: %v", err)
	}
	if fields == nil || fields.HookBead != hookedBeadID {
		t.Fatalf("agent bead fields = %+v, want hook %q", fields, hookedBeadID)
	}
	issue, err := reads.bd.Show(hookedBeadID)
	if err != nil {
		t.Fatalf("Show(%q): %v", hookedBeadID, err)
	}
	if issue.Status != string(beads.StatusOpen) {
		t.Errorf("hooked bead status = %q, want %q", issue.Status, beads.StatusOpen)
	}
}

// dryRunHookReads is a seat with work on its hook for the dry-run listing: the
// manager get fails as TestDryRunVerdict's does, and the fake holds the agent
// bead naming hookedBeadID, with that bead open.
func dryRunHookReads(t *testing.T, target polecatTarget) (dryRunSafetyReads, string) {
	t.Helper()
	const hookedBeadID = "gt-hooked"
	bd := beadsfake.New()
	agentBeadID := polecatBeadIDForRig(target.r, target.rigName, target.polecatName)
	if _, err := bd.Create(beads.CreateOptions{
		ID: agentBeadID, Title: agentBeadID, Labels: []string{"gt:agent"}, Priority: -1,
		Description: beads.FormatAgentDescription(agentBeadID, &beads.AgentFields{
			RoleType: "polecat", Rig: target.rigName, HookBead: hookedBeadID,
		}),
	}); err != nil {
		t.Fatalf("create agent bead: %v", err)
	}
	if _, err := bd.Create(beads.CreateOptions{ID: hookedBeadID, Title: "hooked work", Priority: 2}); err != nil {
		t.Fatalf("create hooked bead: %v", err)
	}
	return dryRunSafetyReads{
		get: func(string) (*polecat.Polecat, error) { return nil, errors.New("no such polecat") },
		bd:  bd,
	}, hookedBeadID
}
