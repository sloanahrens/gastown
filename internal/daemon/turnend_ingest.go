package daemon

import (
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/patrolscan"
)

// ingestTurnEnd brings seat s's intent record up to actorSeat's TURN END note
// on the bead s was slung on, returning a failed bead read or record write so
// the caller logs it; with no slung bead or no matching note it changes nothing.
func ingestTurnEnd(townRoot string, s intent.Seat, actorSeat string, show func(id string) (*beads.Issue, error), now time.Time) error {
	issue, err := slungBeadOfSeat(townRoot, s, show)
	if err != nil {
		return err
	}
	e, ended, ok := turnEndFromBead(issue, actorSeat)
	if !ok {
		return nil
	}
	return intent.IngestTurnEnd(townRoot, s, e, ended, patrolscan.Actor, now)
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
	return intent.TurnEnd{
		TurnState:     note.State,
		ExitType:      note.Exit,
		CleanupStatus: note.Cleanup,
		WorkBead:      issue.ID,
	}, note.Ended, true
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
