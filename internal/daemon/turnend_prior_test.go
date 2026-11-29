package daemon

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
)

// priorSeat is the polecat the sling names in these tests.
func priorSeat() intent.Seat {
	return intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "furiosa"}
}

// TestTurnEndPriorIngests: one call leaves the note's TURN END facts on the
// record of a seat slung on that bead.
func TestTurnEndPriorIngests(t *testing.T) {
	t.Parallel()
	town, seat, ended := t.TempDir(), priorSeat(), turnEndIngestAt(5)
	seedSlungAt(t, town, seat, "gt-abc", turnEndIngestAt(0))
	show := func(string) (*beads.Issue, error) {
		return &beads.Issue{ID: "gt-abc", Notes: land.FormatTurnEndNote(land.TurnEndNote{Seat: "gastown/polecats/furiosa", State: "COMPLETE", Exit: "0", Cleanup: "dirty", Ended: ended})}, nil
	}
	if err := IngestPriorTurnEnd(town, "gastown", "furiosa", show, turnEndIngestAt(9)); err != nil {
		t.Fatalf("IngestPriorTurnEnd = %v, want nil", err)
	}
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if rec.TurnState != "COMPLETE" || rec.ExitType != "0" || rec.CleanupStatus != "dirty" || rec.LastWorkBead != "gt-abc" || !rec.TurnEndedAt.Equal(ended) {
		t.Fatalf("record = %+v, want the note's facts, LastWorkBead gt-abc and TurnEndedAt %s", rec, ended)
	}
}

// TestTurnEndPriorFails: a failed bead read is returned and the record still
// reads as it did before the call.
func TestTurnEndPriorFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		show func(string) (*beads.Issue, error)
	}{
		{"show error", func(string) (*beads.Issue, error) { return nil, errors.New("store unreachable") }},
		{"nil issue", func(string) (*beads.Issue, error) { return nil, nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, seat := t.TempDir(), priorSeat()
			seedSlungAt(t, town, seat, "gt-abc", turnEndIngestAt(0))
			before, err := intent.Read(town, seat)
			if err != nil {
				t.Fatalf("read the record: %v", err)
			}
			if err := IngestPriorTurnEnd(town, "gastown", "furiosa", tc.show, turnEndIngestAt(9)); err == nil {
				t.Fatal("IngestPriorTurnEnd = nil, want an error")
			}
			after, err := intent.Read(town, seat)
			if err != nil {
				t.Fatalf("read the record: %v", err)
			}
			if after.TurnState != "" || after.ExitType != "" || after.LastWorkBead != "" || !after.TurnEndedAt.IsZero() || after.SlungBead != before.SlungBead || !after.UpdatedAt.Equal(before.UpdatedAt) {
				t.Fatalf("record after the failed read = %+v, want it unchanged from %+v", after, before)
			}
		})
	}
}
