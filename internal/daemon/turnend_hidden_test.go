package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
)

// TestTurnEndHiddenUnread pins that a cleanup-only block a gt done wrote after
// an unread full block leaves the record with the full block's turn, the later
// block's cleanup status and the later block's time.
func TestTurnEndHiddenUnread(t *testing.T) {
	t.Parallel()
	town, seat := t.TempDir(), intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}
	seedSlungAt(t, town, seat, "gt-abc", turnEndIngestAt(0))
	notes := land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), State: "COMPLETE", Exit: "0", Cleanup: "clean", Ended: turnEndIngestAt(3)}) +
		"\n" + land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), Cleanup: "uncommitted", Ended: turnEndIngestAt(6)})
	show := func(string) (*beads.Issue, error) { return &beads.Issue{ID: "gt-abc", Notes: notes}, nil }
	if err := ingestTurnEnd(town, seat, seat.String(), show, turnEndIngestAt(9)); err != nil {
		t.Fatalf("ingestTurnEnd = %v, want nil", err)
	}
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if rec.TurnState != "COMPLETE" || rec.ExitType != "0" || rec.CleanupStatus != "uncommitted" || rec.LastWorkBead != "gt-abc" ||
		!rec.TurnEndedAt.Equal(turnEndIngestAt(6)) {
		t.Fatalf("record = %+v, want the full block's turn, cleanup status %q and TurnEndedAt %s", rec, "uncommitted", turnEndIngestAt(6))
	}
}

// TestTurnEndHiddenWriteFails pins that a failed record write is returned for a
// note holding a full block and one holding only a cleanup-only block.
func TestTurnEndHiddenWriteFails(t *testing.T) {
	t.Parallel()
	seat := intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}
	for _, tc := range []struct {
		name  string
		notes string
	}{
		{"full block", land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), State: "COMPLETE", Exit: "0", Ended: turnEndIngestAt(3)})},
		{"only a cleanup-only block", land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), Cleanup: "uncommitted", Ended: turnEndIngestAt(3)})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			seedSlungAt(t, town, seat, "gt-abc", turnEndIngestAt(0))
			// A regular file where the intent lock directory belongs fails the
			// write before it starts, after the slung-bead read succeeds.
			if err := os.RemoveAll(filepath.Join(town, ".runtime", "locks")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(town, ".runtime", "locks"), []byte("not a directory"), 0o644); err != nil {
				t.Fatal(err)
			}
			show := func(string) (*beads.Issue, error) { return &beads.Issue{ID: "gt-abc", Notes: tc.notes}, nil }
			if err := ingestTurnEnd(town, seat, seat.String(), show, turnEndIngestAt(9)); err == nil {
				t.Fatal("ingestTurnEnd = nil, want an error")
			}
		})
	}
}
