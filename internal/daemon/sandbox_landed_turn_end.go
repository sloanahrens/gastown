package daemon

import (
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/polecat"
)

// recordLandedTurnEnd records a landed file-mode seat's finished turn on the
// host. A file-mode gt done pushes the branch and returns before done.Run, so
// the seat never records its turn; the landing proves the turn finished. A refused
// submission proves the same, so the host records its turn through it too (gt-spa805).
//
// Clean is true because the landing worker lands only a branch the seat pushed
// and submitted, and a file-mode gt done refuses uncommitted work before its
// push (refuseUncommittedSeatWork), so the landed head is the whole of the
// seat's work. Clean proves the landed head only, not a commit the seat made
// after its submission and never pushed.
//
// A record not slung on beadID is left alone. So is a record that already
// carries a turn state, with one exception: a HELP stop (ESCALATED, last work
// bead beadID, no cleanup status) is superseded by the landing of its bead, so
// its turn is ended here as well. The landing supersedes what the stopped seat
// left in its sandbox; it does not prove that sandbox clean, and Clean does not
// vouch for it. A stop that recorded a cleanup status of its own is kept
// whatever its exit, since it may name unpushed work. IngestTurnEnd drops a
// turn that does not follow the sling or an earlier end.
func recordLandedTurnEnd(townRoot string, seat intent.Seat, beadID string, now time.Time) error {
	rec, err := intent.Read(townRoot, seat)
	if err != nil {
		return fmt.Errorf("reading the intent record of %s: %w", seat, err)
	}
	helpStop := rec.ExitType == done.ExitEscalated && rec.LastWorkBead == beadID && rec.CleanupStatus == ""
	if rec.SlungBead != beadID || (rec.TurnState != "" && !helpStop) {
		return nil
	}
	return intent.IngestTurnEnd(townRoot, seat, intent.TurnEnd{
		TurnState:     string(beads.AgentStateDone),
		ExitType:      "COMPLETED",
		CleanupStatus: string(polecat.CleanupClean),
		WorkBead:      beadID,
	}, now, patrolscan.Actor, now)
}
