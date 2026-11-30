package daemon

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// retireFactsNow is the fixed record write time the rows use.
var retireFactsNow = time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

// TestAgentBeadRetireFromFacts holds agentRecordFromFacts to its contract: a
// turn state or a work bead gives a record with every field mapped, and facts
// with neither answer false, however much a last work bead survives.
func TestAgentBeadRetireFromFacts(t *testing.T) {
	t.Parallel()
	full := seatfacts.Facts{TurnState: "stuck", ExitType: "DEFERRED", CleanupStatus: "has_unpushed",
		WorkBead: "gt-hook", LastWorkBead: "gt-last", UpdatedAt: retireFactsNow}
	record := patrolscan.AgentRecord{State: "stuck", ExitType: "DEFERRED", CleanupStatus: "has_unpushed",
		HookBead: "gt-hook", LastSourceIssue: "gt-last", UpdatedAt: retireFactsNow}
	noTurn, noWork, noState := full, full, record
	noTurn.TurnState = ""
	noWork.TurnState, noWork.WorkBead = "", ""
	noState.State = ""
	tests := []struct {
		name  string
		facts seatfacts.Facts
		want  patrolscan.AgentRecord
		ok    bool
	}{
		{name: "a turn state gives a record with every field mapped", facts: full, want: record, ok: true},
		{name: "a work bead alone gives a record", facts: noTurn, want: noState, ok: true},
		{name: "neither a turn state nor a work bead answers false, though a last work bead survives", facts: noWork},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := agentRecordFromFacts(tc.facts)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("agentRecordFromFacts(%+v) = %+v, %v, want %+v, %v", tc.facts, got, ok, tc.want, tc.ok)
			}
		})
	}
}
