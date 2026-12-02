package daemon

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// seatHookBead is the bead a seat's facts name as the work it still holds,
// with agentHook when the record names none. A finished turn names no hook: its
// work bead is the work it submitted, which gt done cleared from the agent
// bead's hook. A record with no finished turn that names work still holds it,
// and a recorded turn that names none keeps the agent bead's hook, because
// work_bead is written only at submission (gt-2u8gsj, gt-w9bzv1, gt-cfv8te).
func seatHookBead(facts seatfacts.Facts, agentHook string) string {
	if facts.TurnState == string(beads.AgentStateDone) {
		return ""
	}
	if facts.WorkBead == "" {
		return agentHook
	}
	return facts.WorkBead
}

// seatRecordHook is the work bead the record's own facts name as the hook the
// seat still holds, with no agent bead: "" for a finished turn, whose work
// bead is the work it submitted (gt-cfv8te), otherwise the work bead
// seatfacts.State reads from the facts — a recorded turn's work bead, the
// slung bead of a working seat — and "" for a silent record. The caller switch
// onto it is gt-3wo8n6.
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
// holds: the one its intent record names, else the agent bead's hook it is
// handed (seatHookBead). A record that cannot be read is returned as the
// error, never agentHook, so the caller cannot end a seat on work it failed to
// read.
func (h *patrolScanHost) sandboxSeatWorkBead(rig, name, agentHook string) (string, error) {
	facts, err := seatfacts.Read(h.town(), supervisor.IntentSeat(h.seat(rig, name)))
	if err != nil {
		return "", fmt.Errorf("read the seat facts of %s/%s: %w", rig, name, err)
	}
	return seatHookBead(facts, agentHook), nil
}
