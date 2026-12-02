package daemon

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// seatRecordHook is the work bead the record's own facts name as the hook the
// seat still holds, with no agent bead: "" for a finished turn, whose work
// bead is the work it submitted (gt-cfv8te), otherwise the work bead
// seatfacts.State reads from the facts — a recorded turn's work bead, the
// slung bead of a working seat — and "" for a silent record. Every caller
// answers a seat's hook through it, so no agent bead's hook_bead can supply
// the answer.
func seatRecordHook(facts seatfacts.Facts) string {
	if facts.TurnState == string(beads.AgentStateDone) {
		return ""
	}
	_, workBead, answered := seatfacts.State(facts)
	if !answered {
		return ""
	}
	return workBead
}

// sandboxSeatWorkBead is the bead a sandboxed seat's end reads as the work it
// holds: the one its intent record names (seatRecordHook). A record that
// cannot be read is returned as the error, never an empty hook, so the caller
// cannot end a seat on work it failed to read.
func (h *patrolScanHost) sandboxSeatWorkBead(rig, name string) (string, error) {
	facts, err := seatfacts.Read(h.town(), supervisor.IntentSeat(h.seat(rig, name)))
	if err != nil {
		return "", fmt.Errorf("read the seat facts of %s/%s: %w", rig, name, err)
	}
	return seatRecordHook(facts), nil
}
