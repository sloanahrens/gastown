package daemon

import (
	"io"
	"log"
	"testing"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
)

const (
	turnEndWiringRig  = "gastown"
	turnEndWiringSeat = "toast"
	turnEndWiringBead = "gt-slung"
)

// turnEndWiring is a town with the rigs gastown and otherrig registered and one
// submitted seat, toast, slung on gt-slung in gastown: no polecat directory and
// the bead carries toast's TURN END note. on turns the patrol on or off. rigs
// names the rigs the pass covers.
type turnEndWiring struct {
	d    *Daemon
	seat intent.Seat
}

func newTurnEndWiring(t *testing.T, on bool, rigs []string) *turnEndWiring {
	t.Helper()
	town := t.TempDir()
	registerTestRigs(t, town, map[string]string{turnEndWiringRig: "gt", "otherrig": "ot"})
	bd := newWorkBD(t)
	clock := clockwork.NewFakeClockAt(turnEndIngestAt(9))
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0), clock: clock,
		openWorkBeads: bd.open,
		execCmd:       bd.run,
		rigBeadShowFn: func(_, id string) (*beads.Issue, error) { return &beads.Issue{ID: id}, nil },
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			PatrolScan: &PatrolScanConfig{Enabled: on, Rigs: rigs}}}}
	// The rogue-bd walk is dated to now, so it is not due and the pass starts no tool.
	d.rogueBDRun.record(clock.Now())
	w := &turnEndWiring{d: d, seat: intent.Seat{Rig: turnEndWiringRig, Role: "polecat", Name: turnEndWiringSeat}}
	seedSlungSubmittedSeat(t, town, w.seat, turnEndWiringBead)
	bd.db.Seed(beads.Issue{ID: beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(town, w.seat.Rig), w.seat.Rig, w.seat.Name),
		Description: beads.FormatAgentDescription(w.seat.Name, &beads.AgentFields{RoleType: "polecat", Rig: w.seat.Rig, AgentState: "working"})})
	bd.db.Seed(beads.Issue{ID: turnEndWiringBead, Notes: land.FormatTurnEndNote(land.TurnEndNote{
		Seat: w.seat.Rig + "/polecats/" + w.seat.Name, State: "COMPLETE", Exit: "0", Cleanup: "dirty", Ended: turnEndIngestAt(5)})})
	return w
}

// TestTurnEndPassWiringReads: one runPatrolScanOn pass over the rig that holds
// the seat leaves the TURN END note's facts on the record of a submitted seat
// that has no polecat directory.
func TestTurnEndPassWiringReads(t *testing.T) {
	t.Parallel()
	w := newTurnEndWiring(t, true, nil)
	w.d.runPatrolScanOn(hostWith(w.d, nil))
	rec, err := intent.Read(w.d.config.TownRoot, w.seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if rec.TurnState != "COMPLETE" || rec.ExitType != "0" || rec.CleanupStatus != "dirty" || rec.LastWorkBead != turnEndWiringBead {
		t.Fatalf("record = %+v, want the TURN END facts of %s read by the pass", rec, turnEndWiringBead)
	}
}

// TestTurnEndPassWiringOff: a pass with the patrol_scan patrol off reads
// nothing, leaving the submitted seat's record as the sling left it.
func TestTurnEndPassWiringOff(t *testing.T) {
	t.Parallel()
	w := newTurnEndWiring(t, false, nil)
	w.d.runPatrolScanOn(hostWith(w.d, nil))
	assertTurnEndUnread(t, w)
}

// TestTurnEndPassWiringUncoveredRig: a pass naming another rig leaves an uncovered rig's record as the sling left it.
func TestTurnEndPassWiringUncoveredRig(t *testing.T) {
	t.Parallel()
	w := newTurnEndWiring(t, true, []string{"otherrig"})
	w.d.runPatrolScanOn(hostWith(w.d, nil))
	assertTurnEndUnread(t, w)
}

// assertTurnEndUnread fails unless the record holds only what the sling wrote.
func assertTurnEndUnread(t *testing.T, w *turnEndWiring) {
	t.Helper()
	rec, err := intent.Read(w.d.config.TownRoot, w.seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if rec.TurnState != "" || rec.ExitType != "" || !rec.TurnEndedAt.IsZero() ||
		rec.SlungBead != turnEndWiringBead || !rec.Submitted() {
		t.Fatalf("record = %+v, want the sling's record unchanged", rec)
	}
}
