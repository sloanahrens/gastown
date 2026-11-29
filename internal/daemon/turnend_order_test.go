package daemon

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/patrolscan"
)

// TestTurnEndOrderNoRewrite pins that re-reading the full block the record
// already holds, after its State and Exit were cleared, does not write them
// back: the later cleanup-only block adds its status and time alone.
func TestTurnEndOrderNoRewrite(t *testing.T) {
	t.Parallel()
	town, seat := t.TempDir(), intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}
	seedSlungAt(t, town, seat, "gt-abc", turnEndIngestAt(0))
	full, cleanup := turnEndIngestAt(1), turnEndIngestAt(2)
	if err := intent.IngestTurnEnd(town, seat, intent.TurnEnd{TurnState: "stuck", ExitType: "1", CleanupStatus: "dirty", WorkBead: "gt-abc"}, full, patrolscan.Actor, turnEndIngestAt(3)); err != nil {
		t.Fatalf("seed the ingested full block: %v", err)
	}
	if err := intent.ClearTurnEnd(town, seat, "1", patrolscan.Actor, turnEndIngestAt(3)); err != nil {
		t.Fatalf("seed the cleared exit: %v", err)
	}
	show := func(string) (*beads.Issue, error) {
		return &beads.Issue{ID: "gt-abc", Notes: land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), State: "stuck", Exit: "1", Cleanup: "dirty", Ended: full}) +
			"\n" + land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), Cleanup: "clean", Ended: cleanup})}, nil
	}
	if err := ingestTurnEnd(town, seat, seat.String(), show, turnEndIngestAt(9)); err != nil {
		t.Fatalf("ingestTurnEnd = %v, want nil", err)
	}
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if rec.TurnState != "" || rec.ExitType != "" || rec.CleanupStatus != "clean" || !rec.TurnEndedAt.Equal(cleanup) {
		t.Fatalf("record = %+v, want State and Exit empty, CleanupStatus clean, TurnEndedAt %s", rec, cleanup)
	}
}

// TestTurnEndOrderStale pins that a full block older than the sling is not
// applied: only the newer cleanup-only block's status and time reach the
// record, and no work facts are recorded.
func TestTurnEndOrderStale(t *testing.T) {
	t.Parallel()
	town, seat := t.TempDir(), intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}
	seedSlungAt(t, town, seat, "gt-abc", turnEndIngestAt(5))
	cleanup := turnEndIngestAt(6)
	show := func(string) (*beads.Issue, error) {
		return &beads.Issue{ID: "gt-abc", Notes: land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), State: "COMPLETE", Exit: "0", Cleanup: "dirty", Ended: turnEndIngestAt(1)}) +
			"\n" + land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), Cleanup: "clean", Ended: cleanup})}, nil
	}
	if err := ingestTurnEnd(town, seat, seat.String(), show, turnEndIngestAt(9)); err != nil {
		t.Fatalf("ingestTurnEnd = %v, want nil", err)
	}
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if rec.TurnState != "" || rec.ExitType != "" || rec.LastWorkBead != "" || rec.CleanupStatus != "clean" || !rec.TurnEndedAt.Equal(cleanup) {
		t.Fatalf("record = %+v, want State, Exit and LastWorkBead empty, CleanupStatus clean, TurnEndedAt %s", rec, cleanup)
	}
}

// TestTurnEndOrder pins the order of the two calls: a block with Exit and no
// State records a turn, applied before a later cleanup-only block, and of two
// blocks with the same Ended only the full block is applied.
func TestTurnEndOrder(t *testing.T) {
	t.Parallel()
	seat := intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}
	for _, tc := range []struct {
		name      string
		notes     string
		want      intent.TurnEnd
		wantEnded time.Time
	}{
		{
			name: "exit without State then cleanup",
			notes: land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), Exit: "1", Cleanup: "dirty", Ended: turnEndIngestAt(1)}) +
				"\n" + land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), Cleanup: "clean", Ended: turnEndIngestAt(2)}),
			want:      intent.TurnEnd{ExitType: "1", CleanupStatus: "clean", WorkBead: "gt-abc"},
			wantEnded: turnEndIngestAt(2),
		},
		{
			name: "same Ended applies only the full block",
			notes: land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), State: "COMPLETE", Exit: "0", Cleanup: "dirty", Ended: turnEndIngestAt(1)}) +
				"\n" + land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), Cleanup: "clean", Ended: turnEndIngestAt(1)}),
			want:      intent.TurnEnd{TurnState: "COMPLETE", ExitType: "0", CleanupStatus: "dirty", WorkBead: "gt-abc"},
			wantEnded: turnEndIngestAt(1),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			seedSlungAt(t, town, seat, "gt-abc", turnEndIngestAt(0))
			show := func(string) (*beads.Issue, error) {
				return &beads.Issue{ID: "gt-abc", Notes: tc.notes}, nil
			}
			if err := ingestTurnEnd(town, seat, seat.String(), show, turnEndIngestAt(9)); err != nil {
				t.Fatalf("ingestTurnEnd = %v, want nil", err)
			}
			rec, err := intent.Read(town, seat)
			if err != nil {
				t.Fatalf("read the record: %v", err)
			}
			got := intent.TurnEnd{TurnState: rec.TurnState, ExitType: rec.ExitType, CleanupStatus: rec.CleanupStatus, WorkBead: rec.LastWorkBead}
			if got != tc.want || !rec.TurnEndedAt.Equal(tc.wantEnded) {
				t.Fatalf("record = %+v, TurnEndedAt %s; want %+v, %s", rec, rec.TurnEndedAt, tc.want, tc.wantEnded)
			}
		})
	}
}
