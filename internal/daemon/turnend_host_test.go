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

// TestTurnEndHostAgentRecord: one AgentRecord read brings the seat's record up
// to its TURN END note and answers from that turn end, so the record holds the
// note's facts, no hook, and no fallback to the agent bead is logged.
func TestTurnEndHostAgentRecord(t *testing.T) {
	t.Parallel()
	seat := intent.Seat{Rig: turnEndHostRig, Role: constants.RolePolecat, Name: turnEndHostName}
	who := turnEndHostRig + "/polecats/" + turnEndHostName
	ended := turnEndIngestAt(5)
	town := t.TempDir()
	bd := newWorkBD(t)
	// The bead the seat was slung on, and the agent bead mirroring the same
	// turn. The record answers from its own turn end, so AgentRecord never
	// reads the agent bead.
	bd.db.Seed(beads.Issue{ID: "gt-abc", Notes: land.FormatTurnEndNote(land.TurnEndNote{
		Seat: who, State: "done", Exit: "COMPLETED", Cleanup: "clean", Ended: ended})})
	bd.db.Seed(beads.Issue{
		ID: beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(town, turnEndHostRig), turnEndHostRig, turnEndHostName),
		Description: "role_type: polecat\nrig: " + turnEndHostRig +
			"\nagent_state: done\nhook_bead: null\ncleanup_status: clean\nexit_type: COMPLETED\nlast_source_issue: gt-abc\n",
	})
	var logs strings.Builder
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0), clock: clockwork.NewFakeClockAt(turnEndIngestAt(9))}
	d.openWorkBeads = bd.open
	seedSlungAt(t, town, seat, "gt-abc", turnEndIngestAt(0))
	h := &patrolScanHost{d: d}

	got, err := h.AgentRecord(turnEndHostRig, turnEndHostName)
	if err != nil {
		t.Fatalf("AgentRecord: %v", err)
	}
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	want := patrolscan.AgentRecord{State: "done", ExitType: "COMPLETED", CleanupStatus: "clean", LastSourceIssue: "gt-abc", UpdatedAt: rec.UpdatedAt}
	if got != want {
		t.Fatalf("AgentRecord = %+v, want the record's %+v", got, want)
	}
	if rec.TurnState != "done" || rec.ExitType != "COMPLETED" || rec.CleanupStatus != "clean" ||
		rec.LastWorkBead != "gt-abc" || !rec.TurnEndedAt.Equal(ended) || rec.Actor != patrolscan.Actor {
		t.Fatalf("record = %+v, want the note's facts, TurnEndedAt %s and actor %q", rec, ended, patrolscan.Actor)
	}
	// The record answers from its own turn end, so no fallback line is logged.
	wantLog := ""
	if logs.String() != wantLog {
		t.Fatalf("logged %q, want %q", logs.String(), wantLog)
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
