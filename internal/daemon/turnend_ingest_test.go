package daemon

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
)

func turnEndIngestAt(minute int) time.Time {
	return time.Date(2026, 11, 29, 13, minute, 0, 0, time.UTC)
}

// TestTurnEndFromBeadFinds pins that the seat's note is answered as its facts,
// the bead id and the note's time, over a later block of another seat.
func TestTurnEndFromBeadFinds(t *testing.T) {
	t.Parallel()
	seat, other := "gastown/polecats/furiosa", "gastown/polecats/cheedo"
	issue := &beads.Issue{ID: "gt-m5cay7", Notes: land.FormatTurnEndNote(land.TurnEndNote{Seat: other, State: "FAILED", Exit: "1", Cleanup: "dirty", Ended: turnEndIngestAt(1)}) +
		"\n" + land.FormatTurnEndNote(land.TurnEndNote{Seat: seat, State: "COMPLETE", Exit: "0", Cleanup: "clean", Ended: turnEndIngestAt(2)})}
	want := intent.TurnEnd{TurnState: "COMPLETE", ExitType: "0", CleanupStatus: "clean", WorkBead: "gt-m5cay7"}
	got, ended, ok := turnEndFromBead(issue, seat)
	if !ok || got != want || !ended.Equal(turnEndIngestAt(2)) {
		t.Fatalf("turnEndFromBead(%q, %q) = %+v, %v, %v; want %+v, %v, true", issue.Notes, seat, got, ended, ok, want, turnEndIngestAt(2))
	}
}

// TestTurnEndFromBeadNothing pins each way there is no turn end to answer: no
// issue, no TURN END block, and a block of another seat.
func TestTurnEndFromBeadNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		issue *beads.Issue
	}{
		{"nil issue", nil},
		{"no block", &beads.Issue{ID: "gt-m5cay7", Notes: "READY TO LAND\nBranch: polecat/furiosa/gt-m5cay7"}},
		{"a block of another seat", &beads.Issue{ID: "gt-m5cay7", Notes: land.FormatTurnEndNote(land.TurnEndNote{Seat: "gastown/polecats/cheedo", State: "COMPLETE", Ended: turnEndIngestAt(2)})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ended, ok := turnEndFromBead(tc.issue, "gastown/polecats/furiosa")
			if ok || !ended.IsZero() || got != (intent.TurnEnd{}) {
				t.Errorf("turnEndFromBead(%+v) = %+v, %v, %v; want the zero value, false", tc.issue, got, ended, ok)
			}
		})
	}
}
