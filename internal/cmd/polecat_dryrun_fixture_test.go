package cmd

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// TestDryRunFixture pins the fixture's contract for the dry-run Hook line: a
// seat record at the display's town, naming a hooked bead, and that bead open.
func TestDryRunFixture(t *testing.T) {
	t.Parallel()
	target := dryRunVerdictTarget(t)
	reads, hookedBeadID := dryRunHookReads(t, target)

	rec, err := intent.Read(filepath.Dir(target.r.Path), intent.Seat{Rig: target.rigName, Role: "polecat", Name: target.polecatName})
	if err != nil {
		t.Fatalf("reading the seat record at the display's town: %v", err)
	}
	if rec.SlungBead != hookedBeadID {
		t.Fatalf("seat record slung bead = %q, want hook %q", rec.SlungBead, hookedBeadID)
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
// manager get fails as TestDryRunVerdict's does, the seat's record is slung on
// hookedBeadID, and the fake holds that bead open.
func dryRunHookReads(t *testing.T, target polecatTarget) (dryRunSafetyReads, string) {
	t.Helper()
	const hookedBeadID = "gt-hooked"
	bd := beadsfake.New()
	seatrecord.Write(t, filepath.Dir(target.r.Path), target.rigName, target.polecatName, seatrecord.Fields{
		AgentState: "working", HookBead: hookedBeadID,
	})
	if _, err := bd.Create(beads.CreateOptions{ID: hookedBeadID, Title: "hooked work", Priority: 2}); err != nil {
		t.Fatalf("create hooked bead: %v", err)
	}
	return dryRunSafetyReads{
		get: func(string) (*polecat.Polecat, error) { return nil, errors.New("no such polecat") },
		bd:  bd,
	}, hookedBeadID
}
