package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
)

var slungSeat = intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}

// sessionStartClaimNow is the fixed clock the claim tests inject.
func sessionStartClaimNow() time.Time { return time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC) }

// sessionStartClaim seeds a seat slung on gt-old whose finished turn left its
// facts, lets before break the town, then runs the start's claim for gt-new,
// with the prior-turn read answering notes and the reads and warnings collected.
func sessionStartClaim(t *testing.T, notes string, before func(town string)) (town string, shown, said []string) {
	t.Helper()
	town = t.TempDir()
	if err := intent.RecordSlungBead(town, slungSeat, "gt-old", "gt sling", priorTurnAt(0)); err != nil {
		t.Fatalf("seed the slung bead: %v", err)
	}
	if err := intent.MarkTurnEnded(town, slungSeat, intent.TurnEnd{TurnState: "COMPLETE", ExitType: "0", CleanupStatus: "dirty"}, "gt done", priorTurnAt(1)); err != nil {
		t.Fatalf("seed the turn: %v", err)
	}
	if before != nil {
		before(town)
	}
	markSlungKeepingPriorTurn(town, slungSeat, "deepseek-flash", "gt-new", func(id string) (*beads.Issue, error) {
		shown = append(shown, id)
		return &beads.Issue{ID: id, Notes: notes}, nil
	}, sessionStartClaimNow(), func(format string, args ...any) {
		said = append(said, fmt.Sprintf(format, args...))
	})
	return town, shown, said
}

// TestSessionStartClaimOneWrite: the claim records the agent, the slung bead, a new slung time and clears the old turn.
func TestSessionStartClaimOneWrite(t *testing.T) {
	t.Parallel()
	town, _, said := sessionStartClaim(t, "", nil)
	rec, err := intent.Read(town, slungSeat)
	if err != nil || len(said) != 0 || rec.Agent != "deepseek-flash" || rec.SlungBead != "gt-new" || !rec.SlungAt.Equal(sessionStartClaimNow()) || rec.TurnState != "" || rec.ExitType != "" || rec.CleanupStatus != "" {
		t.Fatalf("record = %+v, warnings %v, err %v; want agent, claim gt-new at %s and the old turn cleared", rec, said, err, sessionStartClaimNow())
	}
}

// TestSessionStartClaimPrior: the prior turn end is ingested before the claim replaces the seat's slung bead.
func TestSessionStartClaimPrior(t *testing.T) {
	t.Parallel()
	note := land.FormatTurnEndNote(land.TurnEndNote{Seat: priorTurnActor, State: "COMPLETE", Exit: "0", Cleanup: "dirty", Ended: priorTurnAt(5)})
	town, shown, said := sessionStartClaim(t, note, nil)
	rec, err := intent.Read(town, slungSeat)
	if err != nil || len(said) != 0 || len(shown) != 1 || shown[0] != "gt-old" || rec.LastWorkBead != "gt-old" || rec.SlungBead != "gt-new" {
		t.Fatalf("shown %v, record %+v, warnings %v, err %v; want gt-old's turn ingested before the claim on gt-new", shown, rec, said, err)
	}
}

// TestSessionStartClaimWarns: a failed claim write warns once with the seat and bead and leaves the record as it was.
func TestSessionStartClaimWarns(t *testing.T) {
	t.Parallel()
	town, _, said := sessionStartClaim(t, "", func(town string) {
		locks := filepath.Join(town, ".runtime", "locks")
		if err := os.RemoveAll(locks); err != nil {
			t.Fatalf("clear the lock dir: %v", err)
		}
		if err := os.WriteFile(locks, nil, 0o644); err != nil {
			t.Fatalf("make the lock dir unusable: %v", err)
		}
	})
	rec, err := intent.Read(town, slungSeat)
	if err != nil || len(said) != 1 || !strings.Contains(said[0], slungSeat.String()) || !strings.Contains(said[0], "gt-new") || rec.SlungBead != "gt-old" {
		t.Fatalf("warnings = %v, record %+v, err %v; want one warning naming seat %s and bead gt-new with the claim unwritten", said, rec, err, slungSeat)
	}
}
