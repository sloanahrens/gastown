package daemon

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
)

// seatReadDaemon is a daemon over town whose bead reads answer bd, whose turn
// ends are dated by a fake clock and whose logs are written to logs.
func seatReadDaemon(town string, bd *workBD, logs *bytes.Buffer) *Daemon {
	return &Daemon{config: &Config{TownRoot: town}, openWorkBeads: bd.open,
		clock: clockwork.NewFakeClockAt(turnEndIngestAt(9)), logger: log.New(logs, "", 0)}
}

// seedSlungSubmittedSeat files seat's submitted record slung on bead before any
// turn note the tests seed.
func seedSlungSubmittedSeat(t *testing.T, town string, seat intent.Seat, bead string) {
	seedIntentRecord(t, town, seat, func(r *intent.Record) {
		r.SlungBead, r.SlungAt, r.Desired = bead, turnEndIngestAt(0), intent.DesiredSubmitted
	})
}

// TestTurnEndSeatReadIngests: one call leaves the TURN END note's facts on the
// record of a submitted seat that has no polecat directory.
func TestTurnEndSeatReadIngests(t *testing.T) {
	t.Parallel()
	rig, name := "gastown", "toast"
	town, seat := t.TempDir(), intent.Seat{Rig: rig, Role: "polecat", Name: name}
	seedSlungSubmittedSeat(t, town, seat, "gt-slung")
	ended := turnEndIngestAt(5)
	bd := newWorkBD(t)
	bd.db.Seed(beads.Issue{ID: beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(town, rig), rig, name),
		Description: beads.FormatAgentDescription(name, &beads.AgentFields{RoleType: "polecat", Rig: rig, AgentState: "working"})})
	bd.db.Seed(beads.Issue{ID: "gt-slung", Notes: land.FormatTurnEndNote(land.TurnEndNote{
		Seat: rig + "/polecats/" + name, State: "COMPLETE", Exit: "0", Cleanup: "dirty", Ended: ended})})
	var logs bytes.Buffer
	d := seatReadDaemon(town, bd, &logs)
	d.readSlungSeat(&patrolScanHost{d: d}, rig, name)
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if rec.TurnState != "COMPLETE" || rec.ExitType != "0" || rec.CleanupStatus != "dirty" ||
		rec.LastWorkBead != "gt-slung" || !rec.TurnEndedAt.Equal(ended) {
		t.Fatalf("record = %+v, want the note's turn facts on gt-slung at %s", rec, ended)
	}
}

// TestTurnEndSeatReadFails: a failed agent record read is logged with the rig,
// the seat and the error, and the seat's record is left unchanged.
func TestTurnEndSeatReadFails(t *testing.T) {
	t.Parallel()
	rig, name := "gastown", "toast"
	town, seat := t.TempDir(), intent.Seat{Rig: rig, Role: "polecat", Name: name}
	seedSlungSubmittedSeat(t, town, seat, "gt-slung")
	bd := newWorkBD(t)
	bd.showErr = errors.New("store unreachable")
	var logs bytes.Buffer
	d := seatReadDaemon(town, bd, &logs)
	d.readSlungSeat(&patrolScanHost{d: d}, rig, name)
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if rec.TurnState != "" || rec.ExitType != "" || !rec.TurnEndedAt.IsZero() ||
		rec.SlungBead != "gt-slung" || !rec.Submitted() {
		t.Fatalf("record = %+v, want it unchanged by the failed read", rec)
	}
	for _, want := range []string{rig, name, "store unreachable"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log = %q, want it to name %q", logs.String(), want)
		}
	}
}
