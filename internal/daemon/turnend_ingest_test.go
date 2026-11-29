package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/patrolscan"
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

// seedSlungBead files the seat's record naming bead as the slung bead.
func seedSlungBead(t *testing.T, town string, seat intent.Seat, bead string) {
	t.Helper()
	if _, err := intent.Update(town, seat, func(r *intent.Record) error { r.SlungBead = bead; return nil }); err != nil {
		t.Fatalf("seed the intent record: %v", err)
	}
}

// TestTurnEndSlungBeadReads: the record's slung bead is shown and answered.
func TestTurnEndSlungBeadReads(t *testing.T) {
	t.Parallel()
	town, seat := t.TempDir(), intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}
	seedSlungBead(t, town, seat, "gt-abc")
	want := &beads.Issue{ID: "gt-abc"}
	var shown []string
	got, err := slungBeadOfSeat(town, seat, func(id string) (*beads.Issue, error) { shown = append(shown, id); return want, nil })
	if err != nil || got != want || len(shown) != 1 || shown[0] != "gt-abc" {
		t.Fatalf("slungBeadOfSeat(%q) = %+v, %v, show=%v; want %+v, nil, [gt-abc]", seat, got, err, shown, want)
	}
}

// TestTurnEndSlungBeadNone: no slung bead answers nil, nil, show never called.
func TestTurnEndSlungBeadNone(t *testing.T) {
	t.Parallel()
	town, seat := t.TempDir(), intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}
	called := false
	got, err := slungBeadOfSeat(town, seat, func(id string) (*beads.Issue, error) { called = true; return &beads.Issue{ID: id}, nil })
	if err != nil || got != nil || called {
		t.Fatalf("slungBeadOfSeat(%q) = %+v, %v, showCalled=%v; want nil, nil, false", seat, got, err, called)
	}
}

// TestTurnEndSlungBeadFails: an unreadable record, a show error and a nil
// issue are each an error, never read as a seat with no bead.
func TestTurnEndSlungBeadFails(t *testing.T) {
	t.Parallel()
	unreadable := func(t *testing.T, town string, seat intent.Seat) {
		if err := os.MkdirAll(filepath.Dir(seat.Path(town)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(seat.Path(town), []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		seed func(*testing.T, string, intent.Seat)
		show func(string) (*beads.Issue, error)
	}{
		{"unreadable record", unreadable, func(string) (*beads.Issue, error) { return &beads.Issue{ID: "gt-abc"}, nil }},
		{"show error", func(t *testing.T, town string, seat intent.Seat) { seedSlungBead(t, town, seat, "gt-abc") }, func(string) (*beads.Issue, error) { return nil, errors.New("store unreachable") }},
		{"nil issue", func(t *testing.T, town string, seat intent.Seat) { seedSlungBead(t, town, seat, "gt-abc") }, func(string) (*beads.Issue, error) { return nil, nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, seat := t.TempDir(), intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}
			tc.seed(t, town, seat)
			if got, err := slungBeadOfSeat(town, seat, tc.show); err == nil || got != nil {
				t.Fatalf("slungBeadOfSeat(%q) = %+v, %v; want nil, error", seat, got, err)
			}
		})
	}
}

// seedSlungAt files the seat's record slung on bead at at, so a later note applies.
func seedSlungAt(t *testing.T, town string, seat intent.Seat, bead string, at time.Time) {
	if err := intent.RecordSlungBead(town, seat, bead, patrolscan.Actor, at); err != nil {
		t.Fatalf("seed the slung bead: %v", err)
	}
}

// TestTurnEndIngestApplyWrites: this seat's TURN END note on its slung bead reaches the record.
func TestTurnEndIngestApplyWrites(t *testing.T) {
	t.Parallel()
	town, seat, ended := t.TempDir(), intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}, turnEndIngestAt(5)
	seedSlungAt(t, town, seat, "gt-abc", turnEndIngestAt(0))
	show := func(string) (*beads.Issue, error) {
		return &beads.Issue{ID: "gt-abc", Notes: land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), State: "COMPLETE", Exit: "0", Cleanup: "dirty", Ended: ended})}, nil
	}
	if err := ingestTurnEnd(town, seat, seat.String(), show, turnEndIngestAt(9)); err != nil {
		t.Fatalf("ingestTurnEnd = %v, want nil", err)
	}
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if rec.TurnState != "COMPLETE" || rec.ExitType != "0" || rec.CleanupStatus != "dirty" || rec.LastWorkBead != "gt-abc" ||
		!rec.TurnEndedAt.Equal(ended) || rec.Actor != patrolscan.Actor {
		t.Fatalf("record = %+v, want the note's facts, TurnEndedAt %s and actor %q", rec, ended, patrolscan.Actor)
	}
}

// TestTurnEndIngestApplyFails: a failed bead read and a failed record write are returned.
func TestTurnEndIngestApplyFails(t *testing.T) {
	t.Parallel()
	seat := intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, string)
		show  func(string) (*beads.Issue, error)
	}{
		{"bead read", func(*testing.T, string) {}, func(string) (*beads.Issue, error) { return nil, errors.New("store unreachable") }},
		{"record write", func(t *testing.T, town string) {
			// A regular file where the intent lock directory belongs fails the
			// update before its write, after the slung-bead read succeeds.
			if err := os.RemoveAll(filepath.Join(town, ".runtime", "locks")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(town, ".runtime", "locks"), []byte("not a directory"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, func(string) (*beads.Issue, error) {
			return &beads.Issue{ID: "gt-abc", Notes: land.FormatTurnEndNote(land.TurnEndNote{Seat: seat.String(), State: "COMPLETE", Ended: turnEndIngestAt(5)})}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			seedSlungAt(t, town, seat, "gt-abc", turnEndIngestAt(0))
			tc.setup(t, town)
			if err := ingestTurnEnd(town, seat, seat.String(), tc.show, turnEndIngestAt(9)); err == nil {
				t.Fatal("ingestTurnEnd = nil, want an error")
			}
		})
	}
}
