package daemon

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// sandboxSeatWorkBead is the bead a sandboxed seat's end reads as the work it
// holds: the one its intent record names, else the agent bead's hook it is
// handed. The record writes work_bead only at submission, so an empty one on a
// recorded turn (an escalated or deferred seat keeps its hook on the bead) still
// falls back to agentHook (gt-w9bzv1). A record that cannot be read is returned
// as the error, never agentHook, so the caller cannot end a seat on work it
// failed to read.
func (h *patrolScanHost) sandboxSeatWorkBead(rig, name, agentHook string) (string, error) {
	facts, err := seatfacts.Read(h.town(), supervisor.IntentSeat(h.seat(rig, name)))
	if err != nil {
		return "", fmt.Errorf("read the seat facts of %s/%s: %w", rig, name, err)
	}
	if facts.WorkBead == "" {
		return agentHook, nil
	}
	return facts.WorkBead, nil
}
