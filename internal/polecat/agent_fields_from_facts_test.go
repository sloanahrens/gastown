package polecat

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// TestAgentFieldsFromFacts compares the whole struct per row, so an unnamed field the code fills fails it.
func TestAgentFieldsFromFacts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		f    seatfacts.Facts
		want beads.AgentFields
	}{
		{
			name: "a turn-ended record",
			f:    seatfacts.Facts{TurnState: "done", ExitType: "COMPLETED", CleanupStatus: "clean", WorkBead: "gt-hook", LastWorkBead: "gt-last", Agent: "claude-sonnet"},
			want: beads.AgentFields{AgentState: "done", HookBead: "gt-hook", ExitType: "COMPLETED", CleanupStatus: "clean", Agent: "claude-sonnet", LastSourceIssue: "gt-last"},
		},
		{
			name: "a working record on an open sling",
			f:    seatfacts.Facts{SlungBead: "gt-slung", CleanupStatus: "has_uncommitted", LastWorkBead: "gt-prev", Agent: "claude-opus"},
			want: beads.AgentFields{AgentState: "working", HookBead: "gt-slung", CleanupStatus: "has_uncommitted", Agent: "claude-opus", LastSourceIssue: "gt-prev"},
		},
		{
			name: "a submitted record",
			f:    seatfacts.Facts{WorkBead: "gt-done", LastWorkBead: "gt-done", Agent: "claude-haiku"},
			want: beads.AgentFields{AgentState: "done", HookBead: "gt-done", Agent: "claude-haiku", LastSourceIssue: "gt-done"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := AgentFieldsFromFacts(tc.f)
			if !ok || got == nil {
				t.Fatalf("AgentFieldsFromFacts(%+v) = %+v, %t, want fields and true", tc.f, got, ok)
			}
			if *got != tc.want {
				t.Errorf("AgentFieldsFromFacts(%+v) = %+v, want %+v", tc.f, *got, tc.want)
			}
		})
	}
}

// TestAgentFieldsFromFactsSilent: facts naming no turn, open sling or work bead answer nothing.
func TestAgentFieldsFromFactsSilent(t *testing.T) {
	t.Parallel()
	got, ok := AgentFieldsFromFacts(seatfacts.Facts{CleanupStatus: "has_stash", LastWorkBead: "gt-last", Agent: "claude-sonnet"})
	if ok || got != nil {
		t.Fatalf("AgentFieldsFromFacts = %+v, %t, want nil, false", got, ok)
	}
}
