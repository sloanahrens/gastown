package daemon

import (
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// agentRecordFromFacts builds the agent record a seat's own intent record
// answers, and reports whether it could. Facts naming a work bead answer every
// field as before; with no turn state recorded the state stays empty, since a
// submitted work bead alone is not a turn that ended.
//
// Facts naming no work bead but recording a turn that ended (a turn state and
// a turn end time) answer that turn with an empty hook. A recorded turn end
// names its bead in LastWorkBead, and the hook stays empty because work_bead
// is written only at submission. The scan reads HookBead only in
// finishedExitEvidence, which asks whether the LastSourceIssue bead is still
// open, so an ESCALATED or DEFERRED seat is answered from the record and not
// from the retired agent bead (gt-tvxjjv).
//
// Other facts naming no work bead answer only when seatfacts.State does, on a
// work bead: a working seat has not submitted, so its open sling names the
// bead it holds, and State and HookBead then come from State.
//
// Anything else answers false and the caller reads the agent bead for the
// turn state: a State answer naming no work bead never means the seat holds no
// work — an escalated or deferred turn keeps its bead open (P2.1, gt-o3ab78,
// gt-jsnbb8). The bead's hook_bead is not read on that path either: the hook
// comes from the record alone (gt-3wo8n6, gt-q23arx).
func agentRecordFromFacts(f seatfacts.Facts) (patrolscan.AgentRecord, bool) {
	state, hookBead := f.TurnState, f.WorkBead
	if f.WorkBead == "" {
		if f.TurnState != "" && !f.TurnEndedAt.IsZero() {
			return patrolscan.AgentRecord{
				State:           f.TurnState,
				ExitType:        f.ExitType,
				CleanupStatus:   f.CleanupStatus,
				LastSourceIssue: f.LastWorkBead,
				UpdatedAt:       f.UpdatedAt,
			}, true
		}
		var answered bool
		if state, hookBead, answered = seatfacts.State(f); !answered || hookBead == "" {
			return patrolscan.AgentRecord{}, false
		}
	}
	return patrolscan.AgentRecord{
		State:           state,
		ExitType:        f.ExitType,
		CleanupStatus:   f.CleanupStatus,
		HookBead:        hookBead,
		LastSourceIssue: f.LastWorkBead,
		UpdatedAt:       f.UpdatedAt,
	}, true
}
