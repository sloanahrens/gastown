package daemon

import (
	"errors"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/sandbox"
)

// TestSeatNameGuardHoldsAnUnrecordedStoppedSandbox: a Stopped sandbox that no
// seat record names keeps its seat name out of the draw; a recorded stop, a
// live sandbox and an unanswered read do not (gt-nk5sja).
func TestSeatNameGuardHoldsAnUnrecordedStoppedSandbox(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		phase    string
		recorded func(string) (bool, error)
		want     []string
	}{
		{name: "unrecorded stopped", phase: "Stopped", recorded: func(string) (bool, error) { return false, nil }, want: []string{"dag"}},
		{name: "recorded stopped", phase: "Stopped", recorded: func(string) (bool, error) { return true, nil }},
		{name: "ready unrecorded", phase: "Ready", recorded: func(string) (bool, error) { return false, nil }},
		{name: "provisioning unrecorded", phase: "Provisioning", recorded: func(string) (bool, error) { return false, nil }},
		{name: "read fails", phase: "Stopped", recorded: func(string) (bool, error) { return false, errors.New("registry unreadable") }},
		{name: "nil recorded", phase: "Stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entries := []sandbox.Entry{{Name: "gt-dag", Phase: tc.phase}}
			guard := NewSeatNameGuard(entries, seatNameGuardNow)
			guard.HoldUnrecorded(entries, tc.recorded, seatNameGuardNow)
			finding, held := guard.Stale("gt-dag")
			if held != (len(tc.want) > 0) {
				t.Fatalf("Stale(gt-dag) = %+v, %v; want held = %v", finding, held, len(tc.want) > 0)
			}
			if held && finding.Phase != tc.phase {
				t.Errorf("finding phase = %q, want %q", finding.Phase, tc.phase)
			}
			if got := guard.Polecats("gt"); !slices.Equal(got, tc.want) {
				t.Errorf("Polecats(gt) = %v, want %v", got, tc.want)
			}
		})
	}
}
