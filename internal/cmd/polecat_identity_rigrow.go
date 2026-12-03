package cmd

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/beads"
)

// rigRowVerdict decides whether a finished gt:agent row may be deleted from its
// rig database, reading and writing nothing. The hook check comes first so a
// corrupt closed row with a live hook is refused, not deleted.
func rigRowVerdict(status string, fields *beads.AgentFields) (deletable bool, reason string) {
	if fields == nil {
		return false, "no agent fields"
	}
	if fields.HookBead != "" {
		return false, fmt.Sprintf("hook_bead %s is still set", fields.HookBead)
	}
	if status == string(beads.StatusClosed) {
		return true, "row is closed"
	}
	if status == string(beads.StatusOpen) {
		if st := beads.AgentState(fields.AgentState); st == beads.AgentStateDone || st == beads.AgentStateNuked {
			return true, fmt.Sprintf("agent state %s", fields.AgentState)
		}
	}
	return false, fmt.Sprintf("row is %s with agent state %q", status, fields.AgentState)
}
