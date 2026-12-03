package polecat

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// TestManagerCleanupRecord: the record's cleanup status answers, and a record
// answering none (empty or silent) answers CleanupUnknown, with no bead.
func TestManagerCleanupRecord(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		rec  intent.Record
		want CleanupStatus
	}{
		{"recorded status", intent.Record{TurnState: "done", CleanupStatus: "clean"}, CleanupClean},
		{"empty status", intent.Record{TurnState: "done"}, CleanupUnknown},
		{"silent record", intent.Record{}, CleanupUnknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
			bd.forgetAgent(mgr.agentBeadID("toast"))
			writeSeatRecord(t, mgr, "toast", tt.rec)
			if got := mgr.getCleanupStatusFromBead("toast"); got != tt.want {
				t.Fatalf("getCleanupStatusFromBead() = %s, want %s", got, tt.want)
			}
		})
	}
}

// TestManagerCleanupRecordUnreadable: an unreadable record answers
// CleanupUnknown even when the agent bead says clean.
func TestManagerCleanupRecordUnreadable(t *testing.T) {
	t.Parallel()
	mgr, _, _, _, _ := canonicalWithPolecats(t, true, "toast")
	writeUnparseable(t, intentSeat(mgr.rig.Name, "toast").Path(mgr.townRoot))
	if got := mgr.getCleanupStatusFromBead("toast"); got != CleanupUnknown {
		t.Fatalf("getCleanupStatusFromBead() = %s, want %s", got, CleanupUnknown)
	}
}

// TestAgentBeadRetireCleanupStatusIgnoresAgentBead: a silent record beside a
// clean agent bead reads CleanupUnknown; the seat record is the status source.
func TestAgentBeadRetireCleanupStatusIgnoresAgentBead(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	bd.Seed(beads.Issue{
		ID:          mgr.agentBeadID("toast"),
		Labels:      []string{"gt:agent"},
		Description: "cleanup_status: clean",
	})
	writeSeatRecord(t, mgr, "toast", intent.Record{})
	if got := mgr.getCleanupStatusFromBead("toast"); got != CleanupUnknown {
		t.Fatalf("getCleanupStatusFromBead() = %s, want %s", got, CleanupUnknown)
	}
}
