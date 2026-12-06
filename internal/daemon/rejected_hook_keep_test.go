package daemon

import "testing"

// TestRejectedSeatHookKeeps pins which hooks keep a rejected seat's sandbox
// (gt-hcccy1): only a hook naming the rejected bead does not keep it.
func TestRejectedSeatHookKeeps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		hook         string
		rejectedBead string
		want         bool
	}{
		{name: "hook equals rejected bead frees the seat", hook: "gt-x", rejectedBead: "gt-x", want: false},
		{name: "hook naming another bead keeps the seat", hook: "gt-y", rejectedBead: "gt-x", want: true},
		{name: "empty hook keeps nothing", hook: "", rejectedBead: "gt-x", want: false},
		{name: "blank hook keeps nothing", hook: "  ", rejectedBead: "gt-x", want: false},
		{name: "empty rejected bead keeps any hook", hook: "gt-x", rejectedBead: "", want: true},
		{name: "blank rejected bead keeps any hook", hook: "gt-x", rejectedBead: "  ", want: true},
		{name: "padded hook equal to rejected bead frees the seat", hook: " gt-x ", rejectedBead: "gt-x", want: false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := rejectedSeatHookKeeps(tc.hook, tc.rejectedBead); got != tc.want {
				t.Errorf("rejectedSeatHookKeeps(%q, %q) = %v, want %v", tc.hook, tc.rejectedBead, got, tc.want)
			}
		})
	}
}
