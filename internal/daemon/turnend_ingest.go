package daemon

import (
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/patrolscan"
)

// ingestTurnEnd brings seat s's intent record up to actorSeat's TURN END notes
// on the bead s was slung on, returning a failed bead read or record write so
// the caller logs it; with no slung bead or no matching note it changes nothing.
//
// The seat's last block that records a turn is ingested first, then its last
// block, each under that block's own Ended, so a later cleanup-only block a
// gt done wrote when it failed early adds its status without hiding the turn it
// followed. Neither call is given the other block's facts or time: passing
// turnEndApplies again would rewrite a State and Exit already ingested and undo
// a later host write. Ended has second precision, so of two blocks in one second
// only the first call applies; a repeat of one block is ignored by the same
// guard, since its Ended does not advance.
func ingestTurnEnd(townRoot string, s intent.Seat, actorSeat string, show func(id string) (*beads.Issue, error), now time.Time) error {
	issue, err := slungBeadOfSeat(townRoot, s, show)
	if err != nil {
		return err
	}
	if e, ended, ok := turnFactsFromBead(issue, actorSeat); ok {
		if err := intent.IngestTurnEnd(townRoot, s, e, ended, patrolscan.Actor, now); err != nil {
			return err
		}
	}
	e, ended, ok := turnEndFromBead(issue, actorSeat)
	if !ok {
		return nil
	}
	return intent.IngestTurnEnd(townRoot, s, e, ended, patrolscan.Actor, now)
}

// ingestSeatTurnEnd brings polecat name's intent record in rig up to the TURN
// END note the seat left on the bead it was slung on, read from rig's database
// and dated by the daemon's clock. A failure is logged with the seat and the
// error and goes no further: AgentRecord reports a record left out of date.
func (h *patrolScanHost) ingestSeatTurnEnd(rig, name string) {
	seat := intent.Seat{Rig: rig, Role: constants.RolePolecat, Name: name}
	who := rig + "/polecats/" + name
	err := ingestTurnEnd(h.town(), seat, who, h.readBeads(rig).Show, h.d.clk().Now())
	if err != nil && h.d.logger != nil {
		h.d.logger.Printf("patrol_scan: %s: turn end not ingested: %v", who, err)
	}
}

// turnEndFromBead answers the turn facts issue's notes record for actorSeat as
// intent.TurnEnd plus the note's time; a nil issue or no block for it is false.
func turnEndFromBead(issue *beads.Issue, actorSeat string) (intent.TurnEnd, time.Time, bool) {
	if issue == nil {
		return intent.TurnEnd{}, time.Time{}, false
	}
	note, ok := land.ParseTurnEndNote(issue.Notes, actorSeat)
	if !ok {
		return intent.TurnEnd{}, time.Time{}, false
	}
	e, ended := turnEndOfNote(issue.ID, note)
	return e, ended, true
}

// turnFactsFromBead answers the turn facts issue's notes record for actorSeat as
// intent.TurnEnd plus the note's time, skipping a later cleanup-only block that
// records no turn; a nil issue or no recording block for it is false.
func turnFactsFromBead(issue *beads.Issue, actorSeat string) (intent.TurnEnd, time.Time, bool) {
	if issue == nil {
		return intent.TurnEnd{}, time.Time{}, false
	}
	note, ok := land.ParseTurnFactsNote(issue.Notes, actorSeat)
	if !ok {
		return intent.TurnEnd{}, time.Time{}, false
	}
	e, ended := turnEndOfNote(issue.ID, note)
	return e, ended, true
}

// turnEndOfNote carries note's turn facts onto the intent.TurnEnd of work bead
// plus the note's time, the conversion both bead readers share.
func turnEndOfNote(workBead string, note land.TurnEndNote) (intent.TurnEnd, time.Time) {
	return intent.TurnEnd{
		TurnState:     note.State,
		ExitType:      note.Exit,
		CleanupStatus: note.Cleanup,
		WorkBead:      workBead,
	}, note.Ended
}

// slungBeadOfSeat answers the bead s's intent record names as the one it was
// slung on, read through show. A record that names no bead answers nil, nil
// without a bead read. An unreadable record, a show error or a nil issue is an
// error, so a caller never reads a failed read as a seat slung on nothing.
func slungBeadOfSeat(townRoot string, s intent.Seat, show func(id string) (*beads.Issue, error)) (*beads.Issue, error) {
	rec, err := intent.Read(townRoot, s)
	if err != nil {
		return nil, fmt.Errorf("read the intent record of %s: %w", s, err)
	}
	if rec.SlungBead == "" {
		return nil, nil
	}
	issue, err := show(rec.SlungBead)
	if err != nil {
		return nil, fmt.Errorf("show the slung bead %s of %s: %w", rec.SlungBead, s, err)
	}
	if issue == nil {
		return nil, fmt.Errorf("the slung bead %s of %s reads as no bead", rec.SlungBead, s)
	}
	return issue, nil
}
