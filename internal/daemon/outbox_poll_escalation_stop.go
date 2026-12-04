package daemon

import (
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// recordEscalationStop records the stop of a file-mode seat that escalated on
// bead: such a seat writes no turn end, so its record would read as working.
// It leaves a record with a turn state, with no slung bead, or slung on another
// bead alone. The caller decides which escalations stop a seat (the poll, gt-8a9g4q).
func (h *patrolScanHost) recordEscalationStop(rig, name, bead string, now time.Time) error {
	seat := supervisor.IntentSeat(h.seat(rig, name))
	rec, err := intent.Read(h.town(), seat)
	if err != nil {
		return fmt.Errorf("read the intent record of %s/%s: %w", rig, name, err)
	}
	if rec.TurnState != "" || rec.SlungBead == "" || rec.SlungBead != bead {
		return nil
	}
	stop := intent.TurnEnd{TurnState: done.DoneTurnState(done.ExitEscalated), ExitType: done.ExitEscalated, WorkBead: bead}
	if err := intent.IngestTurnEnd(h.town(), seat, stop, now, patrolscan.Actor, now); err != nil {
		return fmt.Errorf("record the escalation stop of %s/%s: %w", rig, name, err)
	}
	return nil
}
