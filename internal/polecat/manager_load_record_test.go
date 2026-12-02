package polecat

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// TestManagerLoadRecordWorking: a seat whose work is recorded only in its
// intent record loads as working on the hooked bead the record names. The bead
// is a wisp, which the hooked-bead list skips, so the record is the only source.
func TestManagerLoadRecordWorking(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	bd.forgetAgent(mgr.agentBeadID("toast"))
	bd.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: beads.StatusHooked, Assignee: mgr.assigneeID("toast"), Ephemeral: true})
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "working", WorkBead: "gt-work"})
	p, err := mgr.Get("toast")
	if err != nil {
		t.Fatalf("Get(toast): %v", err)
	}
	if p.State != StateWorking || p.Issue != "gt-work" {
		t.Fatalf("seat = %s on %q, want %s on gt-work", p.State, p.Issue, StateWorking)
	}
}

// TestManagerLoadRecordDone: a done seat recorded only in its intent record
// loads as done, not idle.
func TestManagerLoadRecordDone(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	bd.forgetAgent(mgr.agentBeadID("toast"))
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "done"})
	p, err := mgr.Get("toast")
	if err != nil {
		t.Fatalf("Get(toast): %v", err)
	}
	if p.State != StateDone {
		t.Fatalf("state = %s, want %s", p.State, StateDone)
	}
}

// TestManagerLoadRecordUnreadable: a record that cannot be read is an error,
// never an idle seat.
func TestManagerLoadRecordUnreadable(t *testing.T) {
	t.Parallel()
	mgr, _, _, _, _ := canonicalWithPolecats(t, true, "toast")
	writeUnparseable(t, intentSeat(mgr.rig.Name, "toast").Path(mgr.townRoot))
	if p, err := mgr.Get("toast"); err == nil || p != nil {
		t.Fatalf("Get(toast) = %+v, %v, want an error and no seat", p, err)
	}
}
