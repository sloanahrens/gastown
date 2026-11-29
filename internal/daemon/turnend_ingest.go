package daemon

import (
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
)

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
