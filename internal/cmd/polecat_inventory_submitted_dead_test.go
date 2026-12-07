package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
)

// TestPolecatInventorySubmittedDeadSession is gt-jh9xo4: a seat whose work is
// submitted for landing reads submitted, not stalled, once the patrol has
// sampled its session gone. The sandbox stays listed after gt done, so the
// listed session used to win the state switch as working, and
// effectivePolecatState then rewrote the dead sample to stalled. The agent
// state is working, not done, so the done case does not hide the switch.
func TestPolecatInventorySubmittedDeadSession(t *testing.T) {
	t.Parallel()
	listed := newPolecatSessionSet(polecatTestRegistry(), []string{"gt-topaz"})
	labelled := &beads.Issue{ID: "gt-hook", Status: string(beads.IssueStatusHooked), Assignee: "gastown/polecats/topaz", Labels: []string{"gt:ready-to-land"}}
	unlabelled := &beads.Issue{ID: "gt-hook", Status: string(beads.IssueStatusHooked), Assignee: "gastown/polecats/topaz"}

	tests := []struct {
		name        string
		activeWork  *beads.Issue
		deadSamples int
		wantState   polecat.State
	}{
		{"submitted with one dead sample reads submitted", labelled, 1, polecat.StateSubmitted},
		{"unsubmitted with one dead sample reads stalled", unlabelled, 1, polecat.StateStalled},
		{"submitted with no dead sample reads working", labelled, 0, polecat.StateWorking},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fields := &beads.AgentFields{AgentState: string(beads.AgentStateWorking), CleanupStatus: string(polecat.CleanupClean)}
			item := buildPolecatInventoryItem("gastown", "topaz", fields, tt.activeWork, listed,
				polecatInventoryEnv{DeadSamples: tt.deadSamples})
			got := effectivePolecatState(PolecatListItem{
				State:          item.State,
				Issue:          item.Issue,
				SessionRunning: item.SessionRunning,
			}, item.Spawning)
			assert.Equal(t, tt.wantState, got, "state after effectivePolecatState (item %+v)", item)
		})
	}
}
