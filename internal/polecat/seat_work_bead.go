package polecat

import (
	"errors"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// errSeatWorkBeadNoAgentFields is the refusal for a seat whose agent-bead
// fields could not be read. The record's work_bead is written only at
// submission, so an empty one falls back to the agent bead's hook_bead; with
// no fields there is no fallback source, and answering an empty bead as clean
// would read a missing agent bead as a seat holding no work (gt-a12vg7).
var errSeatWorkBeadNoAgentFields = errors.New("seat work bead: agent bead fields missing")

// seatWorkBead answers the bead a seat's hook is on: the intent record's
// work_bead, or the agent bead's hook_bead for a record that names no work
// bead.
//
// The record's work_bead is written only at submission, so an empty one never
// means the seat holds no work: an escalated or deferred turn keeps its hook
// on the agent bead. The fallback therefore ignores the recorded turn state
// and takes the agent bead's hook whenever the record names no work bead
// (overseer ruling of 11-30, gt-a12vg7).
//
// A record that could not be read is an error with no bead id, never the agent
// bead's hook: a failed read leaves the bead unverified, and answering the bead
// there would read work the record's failure cannot clear (gt-5f7sqt). Missing
// agent-bead fields are the same refusal, because the fallback's source could
// not be read, so there is no bead to answer (gt-a12vg7).
func seatWorkBead(facts seatfacts.Facts, readErr error, fields *beads.AgentFields) (string, error) {
	if readErr != nil {
		return "", readErr
	}
	if fields == nil {
		return "", errSeatWorkBeadNoAgentFields
	}
	if facts.WorkBead != "" {
		return facts.WorkBead, nil
	}
	return fields.HookBead, nil
}
