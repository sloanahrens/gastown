package seatrecord

import (
	"fmt"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
)

// fatalRecorder records the message a refused write fails a test with.
type fatalRecorder struct {
	testing.TB
	msg string
}

func (r *fatalRecorder) Fatalf(format string, args ...any) { r.msg = fmt.Sprintf(format, args...) }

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

// TestWriteFields: the four facts a test puts on its seat reach the record.
func TestWriteFields(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	Write(t, town, "gastown", "nux", Fields{AgentState: "working", HookBead: "gt-abc", ExitType: "COMPLETED", CleanupStatus: "clean", Agent: "claude-sonnet", LastSourceIssue: "gt-old"})
	rec, err := intent.Read(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "nux"})
	if err != nil {
		t.Fatalf("reading the record: %v", err)
	}
	if rec.ExitType != "COMPLETED" || rec.CleanupStatus != "clean" || rec.Agent != "claude-sonnet" || rec.LastWorkBead != "gt-old" {
		t.Fatalf("record = %+v, want the four facts on a working seat", rec)
	}
}

// TestWriteRefusesUnrepresentableState: a state a record cannot hold fails the
// writing test naming the state, and an empty state with an empty hook writes
// the four facts alone.
func TestWriteRefusesUnrepresentableState(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"idle", "spawning", "running", "nuked", ""} {
		t.Run("state_"+state, func(t *testing.T) {
			t.Parallel()
			fake := &fatalRecorder{TB: t}
			Write(fake, t.TempDir(), "gastown", "nux", Fields{AgentState: state, HookBead: "gt-abc"})
			if !strings.Contains(fake.msg, "gt-abc") || state != "" && !strings.Contains(fake.msg, state) {
				t.Fatalf("state %q with a hook bead failed with %q, want a failure naming it", state, fake.msg)
			}
		})
	}
	t.Run("empty_state_empty_hook", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		Write(t, town, "gastown", "nux", Fields{ExitType: "COMPLETED", CleanupStatus: "clean", Agent: "claude-sonnet", LastSourceIssue: "gt-old"})
		rec, err := intent.Read(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "nux"})
		if err != nil {
			t.Fatalf("reading the record: %v", err)
		}
		if rec.SlungBead != "" || rec.TurnState != "" || rec.WorkBead != "" || rec.ExitType != "COMPLETED" || rec.CleanupStatus != "clean" || rec.Agent != "claude-sonnet" || rec.LastWorkBead != "gt-old" {
			t.Fatalf("record = %+v, want the four facts alone", rec)
		}
	})
}
