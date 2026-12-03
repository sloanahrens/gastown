package cmd

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// TestAgentBeadRetireRigRowVerdict drives the decision through one table: the
// Closed/ rows, Open/ rows, HookAndNil/ rows and nil-fields row each assert one
// branch, and each row names the subtest group the acceptance box points at.
func TestAgentBeadRetireRigRowVerdict(t *testing.T) {
	t.Parallel()
	const hook = "gt-wisp-hook"
	tests := []struct {
		name      string
		status    beads.IssueStatus
		fields    *beads.AgentFields
		deletable bool
		reason    string
	}{
		{"Closed/spawning", beads.StatusClosed, &beads.AgentFields{AgentState: string(beads.AgentStateSpawning)}, true, ""},
		{"Closed/working", beads.StatusClosed, &beads.AgentFields{AgentState: string(beads.AgentStateWorking)}, true, ""},
		{"Closed/done", beads.StatusClosed, &beads.AgentFields{AgentState: string(beads.AgentStateDone)}, true, ""},
		{"Closed/stuck", beads.StatusClosed, &beads.AgentFields{AgentState: string(beads.AgentStateStuck)}, true, ""},
		{"Closed/escalated", beads.StatusClosed, &beads.AgentFields{AgentState: string(beads.AgentStateEscalated)}, true, ""},
		{"Closed/idle", beads.StatusClosed, &beads.AgentFields{AgentState: string(beads.AgentStateIdle)}, true, ""},
		{"Closed/running", beads.StatusClosed, &beads.AgentFields{AgentState: string(beads.AgentStateRunning)}, true, ""},
		{"Closed/nuked", beads.StatusClosed, &beads.AgentFields{AgentState: string(beads.AgentStateNuked)}, true, ""},
		{"Closed/awaiting-gate", beads.StatusClosed, &beads.AgentFields{AgentState: string(beads.AgentStateAwaitingGate)}, true, ""},
		{"Closed/patrolling", beads.StatusClosed, &beads.AgentFields{AgentState: string(beads.AgentStatePatrolling)}, true, ""},
		{"Closed/paused", beads.StatusClosed, &beads.AgentFields{AgentState: string(beads.AgentStatePaused)}, true, ""},
		{"Closed/empty", beads.StatusClosed, &beads.AgentFields{}, true, ""},
		{"Open/done", beads.StatusOpen, &beads.AgentFields{AgentState: string(beads.AgentStateDone)}, true, ""},
		{"Open/nuked", beads.StatusOpen, &beads.AgentFields{AgentState: string(beads.AgentStateNuked)}, true, ""},
		{"Open/working", beads.StatusOpen, &beads.AgentFields{AgentState: string(beads.AgentStateWorking)}, false, `"working"`},
		{"Open/spawning", beads.StatusOpen, &beads.AgentFields{AgentState: string(beads.AgentStateSpawning)}, false, `"spawning"`},
		{"Open/idle", beads.StatusOpen, &beads.AgentFields{AgentState: string(beads.AgentStateIdle)}, false, `"idle"`},
		{"Open/stuck", beads.StatusOpen, &beads.AgentFields{AgentState: string(beads.AgentStateStuck)}, false, `"stuck"`},
		{"Open/empty", beads.StatusOpen, &beads.AgentFields{}, false, `""`},
		{"Open/hooked status", beads.IssueStatusHooked, &beads.AgentFields{AgentState: string(beads.AgentStateDone)}, false, `"done"`},
		{"HookAndNil/closed done", beads.StatusClosed, &beads.AgentFields{AgentState: string(beads.AgentStateDone), HookBead: hook}, false, "hook_bead " + hook},
		{"HookAndNil/open done", beads.StatusOpen, &beads.AgentFields{AgentState: string(beads.AgentStateDone), HookBead: hook}, false, "hook_bead " + hook},
		{"HookAndNil/open working", beads.StatusOpen, &beads.AgentFields{AgentState: string(beads.AgentStateWorking), HookBead: hook}, false, "hook_bead " + hook},
		{"HookAndNil/closed empty", beads.StatusClosed, &beads.AgentFields{HookBead: hook}, false, "hook_bead " + hook},
		{"HookAndNil/nil fields", beads.StatusClosed, nil, false, "no agent fields"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ok, reason := rigRowVerdict(string(tt.status), tt.fields)
			if ok != tt.deletable {
				t.Fatalf("deletable = %v, want %v (reason %q)", ok, tt.deletable, reason)
			}
			if tt.reason != "" && !strings.Contains(reason, tt.reason) {
				t.Errorf("reason %q does not name %s", reason, tt.reason)
			}
		})
	}
}
