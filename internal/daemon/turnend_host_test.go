package daemon

import (
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/patrolscan"
)

const turnEndHostRig, turnEndHostName = "gastown", "furiosa"

// turnEndHost is a host whose seat is slung on gt-abc at turnEndIngestAt(0).
func turnEndHost(t *testing.T, bd *workBD, logs *strings.Builder) *patrolScanHost {
	t.Helper()
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(logs, "", 0), clock: clockwork.NewFakeClockAt(turnEndIngestAt(9))}
	d.openWorkBeads = bd.open
	seedSlungAt(t, d.config.TownRoot, intent.Seat{Rig: turnEndHostRig, Role: constants.RolePolecat, Name: turnEndHostName}, "gt-abc", turnEndIngestAt(0))
	return &patrolScanHost{d: d}
}

// TestTurnEndHostIngests: one seat's ingest leaves its note's facts on its record.
func TestTurnEndHostIngests(t *testing.T) {
	t.Parallel()
	bd, ended := newWorkBD(t), turnEndIngestAt(5)
	bd.db.Seed(beads.Issue{ID: "gt-abc", Notes: land.FormatTurnEndNote(land.TurnEndNote{
		Seat: turnEndHostRig + "/polecats/" + turnEndHostName, State: "COMPLETE", Exit: "0", Cleanup: "dirty", Ended: ended})})
	var logs strings.Builder
	h := turnEndHost(t, bd, &logs)
	h.ingestSeatTurnEnd(turnEndHostRig, turnEndHostName)
	rec, err := intent.Read(h.town(), intent.Seat{Rig: turnEndHostRig, Role: constants.RolePolecat, Name: turnEndHostName})
	if err != nil || rec.TurnState != "COMPLETE" || rec.ExitType != "0" || rec.CleanupStatus != "dirty" ||
		rec.LastWorkBead != "gt-abc" || !rec.TurnEndedAt.Equal(ended) || rec.Actor != patrolscan.Actor {
		t.Fatalf("record = %+v, %v; want the note's facts, TurnEndedAt %s and actor %q", rec, err, ended, patrolscan.Actor)
	}
}

// TestTurnEndHostLogsFailure: a failed bead read logs the seat and the error.
func TestTurnEndHostLogsFailure(t *testing.T) {
	t.Parallel()
	bd := newWorkBD(t)
	bd.showErr = errors.New("store unreachable")
	var logs strings.Builder
	h := turnEndHost(t, bd, &logs)
	h.ingestSeatTurnEnd(turnEndHostRig, turnEndHostName)
	if !strings.Contains(logs.String(), turnEndHostRig+"/polecats/"+turnEndHostName) || !strings.Contains(logs.String(), "store unreachable") {
		t.Fatalf("logged %q, want the seat and the error", logs.String())
	}
}

// TestTurnEndHostNoLogger: a host whose daemon has no logger does not panic.
func TestTurnEndHostNoLogger(t *testing.T) {
	t.Parallel()
	bd := newWorkBD(t)
	bd.showErr = errors.New("store unreachable")
	var logs strings.Builder
	h := turnEndHost(t, bd, &logs)
	h.d.logger = nil
	h.ingestSeatTurnEnd(turnEndHostRig, turnEndHostName)
}
