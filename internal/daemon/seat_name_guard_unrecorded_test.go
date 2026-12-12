package daemon

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sandbox"
)

// TestSeatNameGuardHoldsAnUnrecordedStoppedSandbox: a Stopped sandbox that no
// seat record names keeps its seat name out of the draw, first seen at the
// tick; a recorded stop, a live sandbox and no record reader do not. A record
// that cannot be read holds its name and returns its error (gt-nk5sja).
func TestSeatNameGuardHoldsAnUnrecordedStoppedSandbox(t *testing.T) {
	t.Parallel()
	holdNow := seatNameGuardNow.Add(3 * time.Minute)
	for _, tc := range []struct {
		name     string
		phase    string
		recorded func(string) (bool, error)
		want     []string
		wantErrs int
	}{
		{name: "unrecorded stopped", phase: "Stopped", recorded: func(string) (bool, error) { return false, nil }, want: []string{"dag"}},
		{name: "recorded stopped", phase: "Stopped", recorded: func(string) (bool, error) { return true, nil }},
		{name: "ready unrecorded", phase: "Ready", recorded: func(string) (bool, error) { return false, nil }},
		{name: "provisioning unrecorded", phase: "Provisioning", recorded: func(string) (bool, error) { return false, nil }},
		{name: "read fails", phase: "Stopped", recorded: func(string) (bool, error) { return false, errors.New("registry unreadable") }, want: []string{"dag"}, wantErrs: 1},
		{name: "nil recorded", phase: "Stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entries := []sandbox.Entry{{Name: "gt-dag", Phase: tc.phase}}
			guard := NewSeatNameGuard(entries, seatNameGuardNow)
			errs := guard.HoldUnrecorded(entries, tc.recorded, holdNow)
			if len(errs) != tc.wantErrs {
				t.Fatalf("HoldUnrecorded returned %d errors %v, want %d", len(errs), errs, tc.wantErrs)
			}
			finding, held := guard.Stale("gt-dag")
			if held != (len(tc.want) > 0) {
				t.Fatalf("Stale(gt-dag) = %+v, %v; want held = %v", finding, held, len(tc.want) > 0)
			}
			if held && finding.Phase != tc.phase {
				t.Errorf("finding phase = %q, want %q", finding.Phase, tc.phase)
			}
			if held && !finding.Since.Equal(holdNow) {
				t.Errorf("finding first seen = %v, want the tick %v", finding.Since, holdNow)
			}
			if got := guard.Polecats("gt"); !slices.Equal(got, tc.want) {
				t.Errorf("Polecats(gt) = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSeatNameGuardLeavesAFailingNameToObserve: a name Observe already holds
// keeps its phase and first-seen time, and its record is not read again
// (gt-nk5sja).
func TestSeatNameGuardLeavesAFailingNameToObserve(t *testing.T) {
	t.Parallel()
	guard := NewSeatNameGuard([]sandbox.Entry{{Name: "gt-dag", Phase: "Error"}}, seatNameGuardNow)
	before, held := guard.Stale("gt-dag")
	if !held {
		t.Fatal("Observe did not hold gt-dag in phase Error")
	}
	errs := guard.HoldUnrecorded([]sandbox.Entry{{Name: "gt-dag", Phase: "Stopped"}}, func(string) (bool, error) {
		t.Error("the record of a name Observe already holds was read")
		return false, nil
	}, seatNameGuardNow.Add(time.Minute))
	if len(errs) != 0 {
		t.Errorf("HoldUnrecorded returned errors %v, want none", errs)
	}
	after, _ := guard.Stale("gt-dag")
	if after.Phase != before.Phase || !after.Since.Equal(before.Since) {
		t.Errorf("finding = %+v after HoldUnrecorded, want %+v", after, before)
	}
}
