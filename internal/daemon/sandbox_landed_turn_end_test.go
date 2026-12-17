package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/polecat"
)

// TestRecordLandedTurnEnd pins what a landed file-mode seat's record carries
// afterwards, and every record it must leave alone.
func TestRecordLandedTurnEnd(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 4, 21, 0, 0, 0, time.UTC)
	stoppedAt := at.Add(-time.Minute)
	seat := intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}
	const landed = "gt-abc"
	type facts struct {
		slung, state, exit, cleanup, last string
		ended                             time.Time
	}
	slung := func(t *testing.T, town, bead string) {
		t.Helper()
		if err := intent.RecordSlungBead(town, seat, bead, patrolscan.Actor, at.Add(-time.Hour)); err != nil {
			t.Fatalf("seed the slung bead: %v", err)
		}
	}
	recorded := func(t *testing.T, town, cleanup string) {
		slung(t, town, landed)
		if _, err := intent.Update(town, seat, func(r *intent.Record) error {
			r.TurnState, r.ExitType, r.CleanupStatus, r.LastWorkBead = "done", "COMPLETED", cleanup, landed
			return nil
		}); err != nil {
			t.Fatalf("seed the recorded turn: %v", err)
		}
	}
	// stopped seeds the record of a stop on landed, as the host writes it: the
	// turn state DoneTurnState derives from exit, ended before the landing.
	stopped := func(t *testing.T, town, exit, cleanup, last string) {
		slung(t, town, landed)
		if _, err := intent.Update(town, seat, func(r *intent.Record) error {
			r.TurnState, r.ExitType, r.CleanupStatus, r.LastWorkBead, r.TurnEndedAt = done.DoneTurnState(exit), exit, cleanup, last, stoppedAt
			return nil
		}); err != nil {
			t.Fatalf("seed the stop: %v", err)
		}
	}
	for _, tc := range []struct {
		name         string
		seed         func(t *testing.T, town string)
		wantErr      bool
		wantNoRecord bool
		want         facts
	}{
		{"slung on the landed bead with no turn", func(t *testing.T, town string) { slung(t, town, landed) }, false, false,
			facts{landed, "done", "COMPLETED", "clean", landed, at}},
		{"slung on another bead", func(t *testing.T, town string) { slung(t, town, "gt-other") }, false, false,
			facts{slung: "gt-other"}},
		{"a turn already recorded with cleanup has_unpushed", func(t *testing.T, town string) { recorded(t, town, string(polecat.CleanupUnpushed)) }, false, false,
			facts{landed, "done", "COMPLETED", "has_unpushed", landed, time.Time{}}},
		{"a HELP stop on the landed bead with no cleanup status", func(t *testing.T, town string) { stopped(t, town, done.ExitEscalated, "", landed) }, false, false,
			facts{landed, "done", "COMPLETED", "clean", landed, at}},
		{"a HELP stop with a cleanup status of its own", func(t *testing.T, town string) {
			stopped(t, town, done.ExitEscalated, string(polecat.CleanupUnpushed), landed)
		}, false, false,
			facts{landed, "stuck", done.ExitEscalated, "has_unpushed", landed, stoppedAt}},
		{"an escalated stop on another bead", func(t *testing.T, town string) { stopped(t, town, done.ExitEscalated, "", "gt-other") }, false, false,
			facts{landed, "stuck", done.ExitEscalated, "", "gt-other", stoppedAt}},
		{"a deferred stop with no cleanup status", func(t *testing.T, town string) { stopped(t, town, done.ExitDeferred, "", landed) }, false, false,
			facts{landed, "stuck", done.ExitDeferred, "", landed, stoppedAt}},
		{"a seat never slung", nil, false, true, facts{}},
		{"an unreadable record", func(t *testing.T, town string) {
			path := seat.Path(town)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatalf("make the record directory: %v", err)
			}
			if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
				t.Fatalf("write the unreadable record: %v", err)
			}
		}, true, false, facts{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if tc.seed != nil {
				tc.seed(t, town)
			}
			err := recordLandedTurnEnd(town, seat, landed, at)
			switch {
			case tc.wantErr:
				if err == nil || !strings.Contains(err.Error(), seat.String()) {
					t.Fatalf("recordLandedTurnEnd = %v, want an error naming %s", err, seat)
				}
				if data, rerr := os.ReadFile(seat.Path(town)); rerr != nil || string(data) != "{not json" {
					t.Fatalf("unreadable record = %q, %v; want it left as written", data, rerr)
				}
			case err != nil:
				t.Fatalf("recordLandedTurnEnd = %v, want nil", err)
			case tc.wantNoRecord:
				if _, serr := os.Stat(seat.Path(town)); !errors.Is(serr, os.ErrNotExist) {
					t.Fatalf("stat of the seat's record = %v, want no record file", serr)
				}
			default:
				rec, rerr := intent.Read(town, seat)
				if rerr != nil {
					t.Fatalf("read the record: %v", rerr)
				}
				if got := (facts{rec.SlungBead, rec.TurnState, rec.ExitType, rec.CleanupStatus, rec.LastWorkBead, rec.TurnEndedAt}); got != tc.want {
					t.Errorf("record turn facts = %+v, want %+v", got, tc.want)
				}
			}
		})
	}
}
