package seatrecord

import (
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
)

// TestWriteWorking: a working seat reads back slung on its hook bead, with no turn end.
func TestWriteWorking(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	Write(t, town, "gastown", "nux", Fields{AgentState: "working", HookBead: "gt-abc"})
	rec, err := intent.Read(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "nux"})
	if err != nil {
		t.Fatalf("reading the record: %v", err)
	}
	if rec.SlungBead != "gt-abc" || !rec.SlungAt.Equal(slungAt) || !rec.TurnEndedAt.IsZero() || rec.TurnState != "" || rec.ExitType != "" {
		t.Fatalf("record = %+v, want slung gt-abc at %s with no turn end", rec, slungAt)
	}
}

// TestWriteTurnEndStates: a seat whose turn ended as done, stuck or
// awaiting-gate reads back that turn state on its hook bead.
func TestWriteTurnEndStates(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"done", "stuck", "awaiting-gate"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			Write(t, town, "gastown", "nux", Fields{AgentState: state, HookBead: "gt-abc"})
			rec, err := intent.Read(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "nux"})
			if err != nil {
				t.Fatalf("reading the record: %v", err)
			}
			if rec.TurnState != state || rec.WorkBead != "gt-abc" {
				t.Fatalf("record = %+v, want turn_state %q on work bead gt-abc", rec, state)
			}
		})
	}
}
