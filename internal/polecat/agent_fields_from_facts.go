package polecat

import (
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// AgentFieldsFromFacts builds the agent-bead fields a seat's intent facts
// answer, and reports false for a silent record. ActiveMR, PushFailed and
// MRFailed have no writer, and Branch is recorded outside the facts.
func AgentFieldsFromFacts(f seatfacts.Facts) (*beads.AgentFields, bool) {
	state, workBead, answered := seatfacts.State(f)
	if !answered {
		return nil, false
	}
	return &beads.AgentFields{
		AgentState:      state,
		HookBead:        workBead,
		ExitType:        f.ExitType,
		CleanupStatus:   f.CleanupStatus,
		Agent:           f.Agent,
		LastSourceIssue: f.LastWorkBead,
	}, true
}
