package polecat

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// A blank recorded branch (empty or whitespace) takes the trimmed judged branch
// on a copy; the argument keeps its blank Branch and its other fields carry over.
func TestSandboxSeatFieldsWithBranchFillsBlank(t *testing.T) {
	t.Parallel()
	for _, recorded := range []string{"", "   "} {
		fields := &beads.AgentFields{Agent: "devops", HookBead: "gt-1", Branch: recorded}
		got := SandboxSeatFieldsWithBranch(fields, LiveGitState{Branch: " polecat/anchor/gt-1 "})
		if got == fields || got.Branch != "polecat/anchor/gt-1" || got.Agent != "devops" || got.HookBead != "gt-1" {
			t.Errorf("recorded %q: got %+v, want a copy with Branch polecat/anchor/gt-1 and the other fields kept", recorded, *got)
		}
		if fields.Branch != recorded {
			t.Errorf("recorded %q: argument Branch = %q, want it unchanged", recorded, fields.Branch)
		}
	}
}

// Each case returns the fields it was given, the same pointer, unchanged.
func TestSandboxSeatFieldsWithBranchKeeps(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		fields *beads.AgentFields
		judged LiveGitState
	}{
		{"recorded branch kept over a different judged one", &beads.AgentFields{Branch: "polecat/anchor/dv-papfy"}, LiveGitState{Branch: "polecat/anchor/other"}},
		{"nil fields stay nil", nil, LiveGitState{Branch: "polecat/anchor/gt-1"}},
		{"blank judged branch returns fields unchanged", &beads.AgentFields{}, LiveGitState{Branch: ""}},
		{"whitespace-only judged branch returns fields unchanged", &beads.AgentFields{}, LiveGitState{Branch: "   "}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := SandboxSeatFieldsWithBranch(tc.fields, tc.judged); got != tc.fields {
				t.Errorf("got %p, want the same fields %p back", got, tc.fields)
			}
		})
	}
}
