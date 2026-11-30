package daemon

import (
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// agentRecordFromFacts builds the agent record a seat's own intent record
// answers, and reports whether it could. The record describes a finished turn,
// and the facts hold one when they carry a turn state or a work bead; with
// neither they cannot answer, and the caller must read the agent bead
// (P2.1, gt-o3ab78).
//
// Every field maps one to one onto the record, so a reader moved off the bead
// sees what it read before, with UpdatedAt the record's own last write. A last
// work bead alone is not a finished turn: it outlives the hook_bead clear gt
// done writes, so facts holding only that still answer false.
func agentRecordFromFacts(f seatfacts.Facts) (patrolscan.AgentRecord, bool) {
	if f.TurnState == "" && f.WorkBead == "" {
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
