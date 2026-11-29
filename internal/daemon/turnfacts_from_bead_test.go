package daemon

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
)

// TestTurnFactsFromBeadFinds pins that the seat's full block is answered over
// the cleanup-only block a later gt done wrote, with the bead id and the full
// block's time.
func TestTurnFactsFromBeadFinds(t *testing.T) {
	t.Parallel()
	seat := "gastown/polecats/furiosa"
	notes := land.FormatTurnEndNote(land.TurnEndNote{Seat: seat, State: "COMPLETE", Exit: "0", Cleanup: "clean", Ended: turnEndIngestAt(2)}) +
		"\n" + land.FormatTurnEndNote(land.TurnEndNote{Seat: seat, Cleanup: "uncommitted", Ended: turnEndIngestAt(5)})
	issue := &beads.Issue{ID: "gt-md1k9l", Notes: notes}
	want := intent.TurnEnd{TurnState: "COMPLETE", ExitType: "0", CleanupStatus: "clean", WorkBead: "gt-md1k9l"}
	got, ended, ok := turnFactsFromBead(issue, seat)
	if !ok || got != want || !ended.Equal(turnEndIngestAt(2)) {
		t.Fatalf("turnFactsFromBead(%q, %q) = %+v, %v, %v; want %+v, %v, true", notes, seat, got, ended, ok, want, turnEndIngestAt(2))
	}
}

// TestTurnFactsFromBeadNothing pins each way there are no turn facts to answer:
// no issue, notes holding only a cleanup-only block, and a full block of
// another seat.
func TestTurnFactsFromBeadNothing(t *testing.T) {
	t.Parallel()
	seat := "gastown/polecats/furiosa"
	for _, tc := range []struct {
		name  string
		issue *beads.Issue
	}{
		{"nil issue", nil},
		{"only a cleanup-only block", &beads.Issue{ID: "gt-md1k9l", Notes: land.FormatTurnEndNote(land.TurnEndNote{Seat: seat, Cleanup: "uncommitted", Ended: turnEndIngestAt(1)})}},
		{"a full block of another seat", &beads.Issue{ID: "gt-md1k9l", Notes: land.FormatTurnEndNote(land.TurnEndNote{Seat: "gastown/polecats/cheedo", State: "COMPLETE", Exit: "0", Cleanup: "clean", Ended: turnEndIngestAt(2)})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ended, ok := turnFactsFromBead(tc.issue, seat)
			if ok || !ended.IsZero() || got != (intent.TurnEnd{}) {
				t.Errorf("turnFactsFromBead(%+v) = %+v, %v, %v; want the zero value, zero time, false", tc.issue, got, ended, ok)
			}
		})
	}
}
