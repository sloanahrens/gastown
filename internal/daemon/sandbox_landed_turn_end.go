package daemon

import (
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/polecat"
)

// recordLandedTurnEnd records a landed file-mode seat's finished turn on the
// host. A file-mode gt done pushes the branch and returns before done.Run, so
// the seat never records its turn; the landing proves the turn finished.
//
// Clean is true because the landing worker lands only a branch the seat pushed
// and submitted, and a file-mode gt done refuses uncommitted work before its
// push (refuseUncommittedSeatWork), so the landed head is the whole of the
// seat's work. Clean proves the landed head only, not a commit the seat made
// after its submission and never pushed.
//
// A record not slung on beadID, or one that already carries a turn state, is
// left alone: a seat that recorded its own turn keeps it, whatever it says.
// IngestTurnEnd drops a turn that does not follow the sling or an earlier end.
func recordLandedTurnEnd(townRoot string, seat intent.Seat, beadID string, now time.Time) error {
	rec, err := intent.Read(townRoot, seat)
	if err != nil {
		return fmt.Errorf("reading the intent record of %s: %w", seat, err)
	}
	if rec.SlungBead != beadID || rec.TurnState != "" {
		return nil
	}
	return intent.IngestTurnEnd(townRoot, seat, intent.TurnEnd{
		TurnState:     string(beads.AgentStateDone),
		ExitType:      "COMPLETED",
		CleanupStatus: string(polecat.CleanupClean),
		WorkBead:      beadID,
	}, now, patrolscan.Actor, now)
}
