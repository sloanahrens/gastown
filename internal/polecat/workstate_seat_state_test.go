package polecat

import (
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/seatfacts"
)

// TestWorkstateFactsFromSeatWorking is gt-h1fvoq: a record whose sling is open
// and which names no work bead is a seat working on the slung bead, so the fold
// puts that bead in the hook and leaves the caller's state. Without the record's
// state the fold returns the caller's facts unchanged, because neither a turn
// state nor a work bead is set.
func TestWorkstateFactsFromSeatWorking(t *testing.T) {
	t.Parallel()
	base := WorkstateFacts{State: StateIdle}
	facts := seatfacts.Facts{SlungBead: "gt-slung"}
	got, err := workstateFactsFromSeat(base, facts, nil)
	if err != nil {
		t.Fatalf("workstateFactsFromSeat() error = %v, want nil", err)
	}
	want := WorkstateFacts{State: StateIdle, HookBead: "gt-slung"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("workstateFactsFromSeat() = %+v, want %+v", got, want)
	}
}

// TestWorkstateFactsFromSeatSubmitted is gt-h1fvoq: a record naming a work bead
// with no turn state is a submitted seat on that bead, so the fold reads it as
// done on that bead. Without the record's state the fold sets the hook but
// leaves the caller's state, which reads the submitted seat as still active.
func TestWorkstateFactsFromSeatSubmitted(t *testing.T) {
	t.Parallel()
	base := WorkstateFacts{State: StateIdle}
	facts := seatfacts.Facts{WorkBead: "gt-submitted"}
	got, err := workstateFactsFromSeat(base, facts, nil)
	if err != nil {
		t.Fatalf("workstateFactsFromSeat() error = %v, want nil", err)
	}
	want := WorkstateFacts{State: StateDone, HookBead: "gt-submitted"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("workstateFactsFromSeat() = %+v, want %+v", got, want)
	}
}
