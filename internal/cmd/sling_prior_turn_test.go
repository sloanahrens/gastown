package cmd

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
)

// priorTurnActor is the seat string the daemon writes a polecat's TURN END note
// under, and the string IngestPriorTurnEnd matches the note against.
const priorTurnActor = "gastown/polecats/furiosa"

// priorTurnAt is a fixed clock, minute into the chain, so no test reads time.Now.
func priorTurnAt(minute int) time.Time {
	return time.Date(2026, 11, 29, 13, minute, 0, 0, time.UTC)
}

// TestSlingPriorTurnIngestKept: a seat slung on a bead whose TURN END note is
// unread has that note recorded, with last_work_bead naming the bead.
func TestSlingPriorTurnIngestKept(t *testing.T) {
	t.Parallel()
	town, seat, ended := t.TempDir(), slungSeat, priorTurnAt(5)
	if err := intent.RecordSlungBead(town, seat, "gt-abc", "gt sling", priorTurnAt(0)); err != nil {
		t.Fatalf("seed the slung bead: %v", err)
	}
	show := func(string) (*beads.Issue, error) {
		return &beads.Issue{ID: "gt-abc", Notes: land.FormatTurnEndNote(land.TurnEndNote{Seat: priorTurnActor, State: "COMPLETE", Exit: "0", Cleanup: "dirty", Ended: ended})}, nil
	}
	ingestPriorTurn(town, seat, show, priorTurnAt(9), func(f string, a ...any) { t.Errorf("unexpected warning: %s", fmt.Sprintf(f, a...)) })
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if rec.TurnState != "COMPLETE" || rec.ExitType != "0" || rec.CleanupStatus != "dirty" || rec.LastWorkBead != "gt-abc" || !rec.TurnEndedAt.Equal(ended) {
		t.Fatalf("record = %+v, want the note's facts, LastWorkBead gt-abc and TurnEndedAt %s", rec, ended)
	}
}

// TestSlingPriorTurnIngestWarns: a failed bead read warns with the seat and the
// error and leaves the record unchanged.
func TestSlingPriorTurnIngestWarns(t *testing.T) {
	t.Parallel()
	town, seat := t.TempDir(), slungSeat
	if err := intent.RecordSlungBead(town, seat, "gt-abc", "gt sling", priorTurnAt(0)); err != nil {
		t.Fatalf("seed the slung bead: %v", err)
	}
	before, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	var said []string
	show := func(string) (*beads.Issue, error) { return nil, errors.New("store unreachable") }
	ingestPriorTurn(town, seat, show, priorTurnAt(9), func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) })
	if len(said) != 1 || !strings.Contains(said[0], seat.String()) || !strings.Contains(said[0], "store unreachable") {
		t.Fatalf("warnings = %v, want one naming the seat %s and the error", said, seat)
	}
	after, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if after.TurnState != "" || after.ExitType != "" || after.LastWorkBead != "" || !after.TurnEndedAt.IsZero() || after.SlungBead != before.SlungBead || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("record after the failed read = %+v, want it unchanged from %+v", after, before)
	}
}
