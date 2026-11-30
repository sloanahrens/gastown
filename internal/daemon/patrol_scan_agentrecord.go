package daemon

import (
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// agentRecordFromFacts builds the agent record a seat's own intent record
// answers, and reports whether it could. An empty work bead answers false
// whatever the turn state: the record's work_bead is written only at
// submission, so an empty one never means the seat holds no work — an
// escalated or deferred turn keeps its hook on the agent bead, and the caller
// must read the agent bead instead (P2.1, gt-o3ab78, gt-jsnbb8).
//
// Every field maps one to one onto the record, so a reader moved off the bead
// sees what it read before, with UpdatedAt the record's own last write. A last
// work bead alone is not a finished turn and answers false the same way: it
// outlives the hook_bead clear gt done writes.
func agentRecordFromFacts(f seatfacts.Facts) (patrolscan.AgentRecord, bool) {
	if f.WorkBead == "" {
		return patrolscan.AgentRecord{}, false
	}
	return patrolscan.AgentRecord{
		State:           f.TurnState,
		ExitType:        f.ExitType,
		CleanupStatus:   f.CleanupStatus,
		HookBead:        f.WorkBead,
		LastSourceIssue: f.LastWorkBead,
		UpdatedAt:       f.UpdatedAt,
	}, true
}
