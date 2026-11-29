package cmd

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
)

// TestSlingPriorTurnMarkKept: the prior turn's bead survives the sling's own
// MarkSlung, which clears the turn facts the finished session left.
func TestSlingPriorTurnMarkKept(t *testing.T) {
	t.Parallel()
	town, seat, ended := t.TempDir(), slungSeat, priorTurnAt(5)
	if err := intent.RecordSlungBead(town, seat, "gt-abc", "gt sling", priorTurnAt(0)); err != nil {
		t.Fatalf("seed the slung bead: %v", err)
	}
	show := func(string) (*beads.Issue, error) {
		return &beads.Issue{ID: "gt-abc", Notes: land.FormatTurnEndNote(land.TurnEndNote{Seat: priorTurnActor, State: "COMPLETE", Exit: "0", Cleanup: "dirty", Ended: ended})}, nil
	}
	markSlungKeepingPriorTurn(town, seat, "deepseek-flash", show, priorTurnAt(9), func(f string, a ...any) { t.Errorf("unexpected warning: %s", fmt.Sprintf(f, a...)) })
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if rec.LastWorkBead != "gt-abc" || rec.Agent != "deepseek-flash" || rec.SlungBead != "" || rec.TurnState != "" || rec.ExitType != "" || rec.CleanupStatus != "" || !rec.TurnEndedAt.IsZero() {
		t.Fatalf("record = %+v, want LastWorkBead gt-abc, agent deepseek-flash and the turn facts cleared", rec)
	}
}

// TestSlingPriorTurnMarkWarns: a record that cannot be read or written warns
// with the seat and the error instead of stopping the sling.
func TestSlingPriorTurnMarkWarns(t *testing.T) {
	t.Parallel()
	t.Run("unreadable and unwritable record", func(t *testing.T) {
		t.Parallel()
		town, seat := t.TempDir(), slungSeat
		if err := os.MkdirAll(seat.Path(town), 0o755); err != nil {
			t.Fatalf("make the record unreadable: %v", err)
		}
		var said []string
		markSlungKeepingPriorTurn(town, seat, "deepseek-flash", func(string) (*beads.Issue, error) { return nil, nil }, priorTurnAt(9), func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) })
		if len(said) != 2 || !strings.Contains(said[0], seat.String()) || !strings.Contains(said[1], seat.String()) {
			t.Fatalf("warnings = %v, want one for the ingest and one for MarkSlung, each naming the seat %s", said, seat)
		}
	})
	t.Run("failed bead read does not stop MarkSlung", func(t *testing.T) {
		t.Parallel()
		town, seat := t.TempDir(), slungSeat
		if err := intent.RecordSlungBead(town, seat, "gt-abc", "gt sling", priorTurnAt(0)); err != nil {
			t.Fatalf("seed the slung bead: %v", err)
		}
		var said []string
		markSlungKeepingPriorTurn(town, seat, "deepseek-flash", func(string) (*beads.Issue, error) { return nil, errors.New("store unreachable") }, priorTurnAt(9), func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) })
		rec, err := intent.Read(town, seat)
		if err != nil || rec.Agent != "deepseek-flash" {
			t.Fatalf("record = %+v, err %v, want the agent recorded after the failed read", rec, err)
		}
		if len(said) != 1 || !strings.Contains(said[0], seat.String()) || !strings.Contains(said[0], "store unreachable") {
			t.Fatalf("warnings = %v, want one naming the seat %s and the error", said, seat)
		}
	})
}
