package daemon

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
)

// seedTurnEndSeat files seat name's submitted record slung on gt-name, its
// polecat agent bead and gt-name's TURN END note that ended at turnEndIngestAt(minute).
func seedTurnEndSeat(t *testing.T, town, rig string, bd *workBD, name string, minute int) {
	t.Helper()
	bead := "gt-" + name
	seedSlungSubmittedSeat(t, town, intent.Seat{Rig: rig, Role: "polecat", Name: name}, bead)
	bd.db.Seed(beads.Issue{ID: beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(town, rig), rig, name),
		Description: beads.FormatAgentDescription(name, &beads.AgentFields{RoleType: "polecat", Rig: rig, AgentState: "working"})})
	bd.db.Seed(beads.Issue{ID: bead, Notes: land.FormatTurnEndNote(land.TurnEndNote{
		Seat: rig + "/polecats/" + name, State: "COMPLETE", Exit: "0", Cleanup: "clean", Ended: turnEndIngestAt(minute)})})
}

// TestTurnEndPassReadsEverySeat: one call reads both slung seats of a rig,
// leaving each TURN END note's facts on the record of the seat that left it.
func TestTurnEndPassReadsEverySeat(t *testing.T) {
	t.Parallel()
	town, rig := t.TempDir(), "gastown"
	bd := newWorkBD(t)
	var logs bytes.Buffer
	d := seatReadDaemon(town, bd, &logs)
	for _, name := range []string{"cheedo", "furiosa"} {
		seedTurnEndSeat(t, town, rig, bd, name, 5)
	}
	d.readSlungSeats(&patrolScanHost{d: d}, rig)
	for _, name := range []string{"cheedo", "furiosa"} {
		rec, err := intent.Read(town, intent.Seat{Rig: rig, Role: "polecat", Name: name})
		if err != nil {
			t.Fatalf("read %s's record: %v", name, err)
		}
		if rec.TurnState != "COMPLETE" || rec.ExitType != "0" || rec.SlungBead != "gt-"+name {
			t.Fatalf("%s record = %+v, want the TURN END facts on gt-%s", name, rec, name)
		}
	}
}

// TestTurnEndPassUnreadable: an unreadable intent record is logged with the rig
// and its seat, and the readable seat is still read.
func TestTurnEndPassUnreadable(t *testing.T) {
	t.Parallel()
	town, rig := t.TempDir(), "gastown"
	bd := newWorkBD(t)
	var logs bytes.Buffer
	d := seatReadDaemon(town, bd, &logs)
	seedTurnEndSeat(t, town, rig, bd, "toast", 5)
	mustWrite(t, filepath.Join(constants.TownRuntimePath(town), "agents", rig, "polecat.furiosa.json"), []byte("{not json"))
	d.readSlungSeats(&patrolScanHost{d: d}, rig)
	for _, want := range []string{rig + "/furiosa", "slung seats not listed"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log = %q, want it to name %q", logs.String(), want)
		}
	}
	rec, err := intent.Read(town, intent.Seat{Rig: rig, Role: "polecat", Name: "toast"})
	if err != nil {
		t.Fatalf("read toast's record: %v", err)
	}
	if rec.TurnState != "COMPLETE" || rec.ExitType != "0" || rec.SlungBead != "gt-toast" {
		t.Fatalf("toast record = %+v, want the readable seat read despite the failure", rec)
	}
}
