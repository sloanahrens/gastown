package polecat

import (
	"errors"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/seatfacts"
)

// TestAgentBeadRetireWorkstateSame is gt-2q6eqx: each work-state answer is the
// same whether the seat's work bead and turn state come from the intent record
// or from the agent bead. base is what the caller knows before it reads either
// source (the live session, git and cleanup facts), and the record supplies
// what the bead would have supplied.
func TestAgentBeadRetireWorkstateSame(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		bead  WorkstateFacts
		base  WorkstateFacts
		facts seatfacts.Facts
	}{
		{
			name:  "a done turn is reusable from either source",
			bead:  WorkstateFacts{State: StateDone, CleanupStatus: CleanupClean, HookBeadSafe: true},
			base:  WorkstateFacts{State: StateIdle, CleanupStatus: CleanupClean, HookBeadSafe: true},
			facts: seatfacts.Facts{TurnState: "done"},
		},
		{
			name:  "a done turn holding its work bead answers the same",
			bead:  WorkstateFacts{State: StateDone, CleanupStatus: CleanupClean, HookBead: "gt-work", HookBeadSafe: true},
			base:  WorkstateFacts{State: StateIdle, CleanupStatus: CleanupClean, HookBeadSafe: true},
			facts: seatfacts.Facts{TurnState: "done", WorkBead: "gt-work"},
		},
		{
			name:  "a done turn with a recorded dirty tree needs recovery from either source",
			bead:  WorkstateFacts{State: StateDone, CleanupStatus: CleanupUncommitted, HookBead: "gt-work", HookBeadSafe: true},
			base:  WorkstateFacts{State: StateIdle, CleanupStatus: CleanupUncommitted, HookBeadSafe: true},
			facts: seatfacts.Facts{TurnState: "done", WorkBead: "gt-work"},
		},
		{
			name:  "a submitted turn is submitted from either source",
			bead:  WorkstateFacts{State: StateSubmitted, CleanupStatus: CleanupClean, HookBead: "gt-work", HookBeadSafe: true, HookBeadSubmitted: true},
			base:  WorkstateFacts{State: StateIdle, CleanupStatus: CleanupClean, HookBeadSafe: true, HookBeadSubmitted: true},
			facts: seatfacts.Facts{TurnState: "done", WorkBead: "gt-work"},
		},
		{
			name:  "a stuck turn needs recovery from either source",
			bead:  WorkstateFacts{State: StateStalled, CleanupStatus: CleanupClean, HookBead: "gt-work", HookBeadSafe: true},
			base:  WorkstateFacts{State: StateStalled, CleanupStatus: CleanupClean, HookBeadSafe: true},
			facts: seatfacts.Facts{TurnState: "stuck", WorkBead: "gt-work"},
		},
		{
			name:  "an awaiting-gate turn needs recovery from either source",
			bead:  WorkstateFacts{State: StateStalled, CleanupStatus: CleanupClean, HookBead: "gt-work", HookBeadSafe: true},
			base:  WorkstateFacts{State: StateStalled, CleanupStatus: CleanupClean, HookBeadSafe: true},
			facts: seatfacts.Facts{TurnState: "awaiting-gate", WorkBead: "gt-work"},
		},
		{
			name:  "a hook the caller found unsafe still blocks from either source",
			bead:  WorkstateFacts{State: StateDone, CleanupStatus: CleanupClean, HookBead: "gt-work"},
			base:  WorkstateFacts{State: StateIdle, CleanupStatus: CleanupClean},
			facts: seatfacts.Facts{TurnState: "done", WorkBead: "gt-work"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fromBead := DecideWorkstate(NewWorkstateInput(tc.bead))
			folded, err := workstateFactsFromSeat(tc.base, tc.facts, nil)
			if err != nil {
				t.Fatalf("workstateFactsFromSeat() error = %v, want nil", err)
			}
			fromRecord := DecideWorkstate(NewWorkstateInput(folded))
			if !reflect.DeepEqual(fromRecord, fromBead) {
				t.Fatalf("the record's answer = %+v, the bead's = %+v", fromRecord, fromBead)
			}
		})
	}
}

// TestAgentBeadRetireWorkstateFallback is gt-2q6eqx: a seat whose record holds
// no finished-turn fact and no work bead predates the intent fields, so the
// agent bead's facts answer exactly as today.
func TestAgentBeadRetireWorkstateFallback(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		bead  WorkstateFacts
		facts seatfacts.Facts
	}{
		{
			name:  "an empty record",
			bead:  WorkstateFacts{State: StateDone, CleanupStatus: CleanupClean, HookBead: "gt-work", HookBeadSafe: false},
			facts: seatfacts.Facts{},
		},
		{
			name:  "a record naming only the last work bead",
			bead:  WorkstateFacts{State: StateIdle, CleanupStatus: CleanupClean, HookBeadSafe: true},
			facts: seatfacts.Facts{LastWorkBead: "gt-last"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := workstateFactsFromSeat(tc.bead, tc.facts, nil)
			if err != nil {
				t.Fatalf("workstateFactsFromSeat() error = %v, want nil", err)
			}
			if !reflect.DeepEqual(got, tc.bead) {
				t.Fatalf("workstateFactsFromSeat() = %+v, want the agent bead's facts %+v", got, tc.bead)
			}
		})
	}
}

// TestAgentBeadRetireWorkstateUnreadable is gt-2q6eqx: an unreadable intent
// record is an error with no facts, never a fallback to the agent bead.
func TestAgentBeadRetireWorkstateUnreadable(t *testing.T) {
	t.Parallel()
	readErr := errors.New("reading seat facts: record unreadable")
	bead := WorkstateFacts{State: StateDone, CleanupStatus: CleanupClean, HookBead: "gt-work", HookBeadSafe: true}
	got, err := workstateFactsFromSeat(bead, seatfacts.Facts{TurnState: "done", WorkBead: "gt-work"}, readErr)
	if !errors.Is(err, readErr) {
		t.Fatalf("workstateFactsFromSeat() error = %v, want %v", err, readErr)
	}
	if !reflect.DeepEqual(got, WorkstateFacts{}) {
		t.Fatalf("workstateFactsFromSeat() = %+v, want no facts on a record it could not read", got)
	}
}

// TestAgentBeadRetireWorkstateRecordFacts is gt-2q6eqx: the record answers the
// bead the decision reads as the hook and the done state, an empty work_bead
// keeps the agent bead's hook, and every other lifecycle state is left to the
// caller.
func TestAgentBeadRetireWorkstateRecordFacts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		base  WorkstateFacts
		facts seatfacts.Facts
		want  WorkstateFacts
	}{
		{
			name:  "a done turn is the seat's done state",
			base:  WorkstateFacts{State: StateIdle},
			facts: seatfacts.Facts{TurnState: "done"},
			want:  WorkstateFacts{State: StateDone},
		},
		{
			name:  "a done turn is read in any case and spacing",
			base:  WorkstateFacts{State: StateIdle},
			facts: seatfacts.Facts{TurnState: " Done "},
			want:  WorkstateFacts{State: StateDone},
		},
		{
			name:  "the record's work bead is the hook",
			base:  WorkstateFacts{State: StateIdle, HookBead: "gt-old"},
			facts: seatfacts.Facts{TurnState: "done", WorkBead: "gt-new"},
			want:  WorkstateFacts{State: StateDone, HookBead: "gt-new"},
		},
		{
			name:  "a finished turn with no work bead keeps the agent bead's hook",
			base:  WorkstateFacts{State: StateIdle, HookBead: "gt-old"},
			facts: seatfacts.Facts{TurnState: "done"},
			want:  WorkstateFacts{State: StateDone, HookBead: "gt-old"},
		},
		{
			name:  "a stuck turn leaves the caller's state",
			base:  WorkstateFacts{State: StateStalled},
			facts: seatfacts.Facts{TurnState: "stuck", WorkBead: "gt-work"},
			want:  WorkstateFacts{State: StateStalled, HookBead: "gt-work"},
		},
		{
			name:  "an awaiting-gate turn leaves the caller's state",
			base:  WorkstateFacts{State: StateStalled},
			facts: seatfacts.Facts{TurnState: "awaiting-gate", WorkBead: "gt-work"},
			want:  WorkstateFacts{State: StateStalled, HookBead: "gt-work"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := workstateFactsFromSeat(tc.base, tc.facts, nil)
			if err != nil {
				t.Fatalf("workstateFactsFromSeat() error = %v, want nil", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("workstateFactsFromSeat() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
