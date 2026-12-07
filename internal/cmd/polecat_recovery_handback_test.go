package cmd

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
)

func TestRecoveryHookHandedBack(t *testing.T) {
	t.Parallel()
	paused, spawning := string(beads.AgentStatePaused), string(beads.AgentStateSpawning)
	emberSeat, nuxSeat := "gastown/polecats/ember", "gastown/polecats/nux"
	open := &beads.Issue{ID: "gt-work", Status: string(beads.StatusOpen)}
	assigned := &beads.Issue{ID: "gt-work", Status: string(beads.StatusOpen), Assignee: nuxSeat}
	closed := &beads.Issue{ID: "gt-work", Status: string(beads.StatusClosed)}
	lookupErr := errors.New("dolt unreachable")
	blockedOpen := polecat.HookBeadDisposition{Blocker: "hook_bead=gt-work status=open"}
	blockedLookup := polecat.HookBeadDisposition{Blocker: "hook_bead=gt-work status=lookup_error: dolt unreachable"}
	safe := polecat.HookBeadDisposition{Safe: true, Terminal: true}

	tests := []struct {
		name        string
		hookBead    string
		agentState  string
		seatAddress string
		bd          issueShower
		classified  polecat.HookBeadDisposition
		want        bool
	}{
		{"paused seat with an open unassigned bead is a handback", "gt-work", paused, emberSeat, fakeIssueShower{issue: open}, blockedOpen, true},
		{"spawning seat with the same bead is still starting", "gt-work", spawning, emberSeat, fakeIssueShower{issue: open}, blockedOpen, false},
		{"assigned bead is still held work", "gt-work", paused, nuxSeat, fakeIssueShower{issue: assigned}, blockedOpen, false},
		{"assigned bead on another seat is a handback", "gt-work", paused, emberSeat, fakeIssueShower{issue: assigned}, blockedOpen, true},
		{"hook the classifier already reads safe is not a handback", "gt-work", paused, emberSeat, fakeIssueShower{issue: closed}, safe, false},
		{"failed lookup keeps the classifier's blocker", "gt-work", paused, emberSeat, fakeIssueShower{err: lookupErr}, blockedLookup, false},
		{"nil reader proves nothing", "gt-work", paused, emberSeat, nil, blockedOpen, false},
		{"empty hook names no bead to hand back", "", paused, emberSeat, fakeIssueShower{issue: open}, blockedOpen, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := recoveryHookHandedBack(tt.bd, tt.hookBead, tt.agentState, tt.seatAddress, tt.classified); got != tt.want {
				t.Errorf("recoveryHookHandedBack(%q, %q, %q, %+v) = %v, want %v", tt.hookBead, tt.agentState, tt.seatAddress, tt.classified, got, tt.want)
			}
		})
	}
}
