package cmd

import (
	"errors"
	"testing"
)

// TestSlingInlineHookExpectsTheHolderItRead (gt-vj4h42): a hand sling to a
// target that is not a rig guards its hook write on the assignee read at the
// start, or on "" after an unhook succeeded, and returns a refused hook error.
func TestSlingInlineHookExpectsTheHolderItRead(t *testing.T) {
	t.Parallel()
	const holder, target = "gastown/polecats/Nux", "gastown/crew/operator"
	hookFailed := errors.New("hook write failed")
	cases := []struct {
		name    string
		bead    beadInfo
		force   bool
		unhook  func(h *slingHarness) error
		hookErr error
		want    string
	}{
		{name: "non-rig unassigned", bead: beadInfo{}, want: ""},
		{name: "non-rig held", bead: beadInfo{Assignee: holder}, force: true, want: holder},
		{name: "forced sling, unhook succeeds", bead: beadInfo{Status: "hooked", Assignee: holder}, force: true, want: "",
			unhook: func(h *slingHarness) error {
				h.beads[slingBead].Status, h.beads[slingBead].Assignee = "open", ""
				return nil
			}},
		{name: "forced sling, unhook fails", bead: beadInfo{Status: "hooked", Assignee: holder}, force: true, want: holder,
			unhook: func(*slingHarness) error { return errors.New("unhook failed") }},
		{name: "hook error returned", bead: beadInfo{}, hookErr: hookFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSlingHarness(t)
			h.addBead(slingBead, tc.bead)
			h.run.opts.force = tc.force
			if tc.unhook != nil {
				h.run.unhook = func(_, id, _, _ string) error { return tc.unhook(h) }
			}
			var got *string
			orig := h.run.hook
			h.run.hook = func(id, agent, dir, town string, f *beadFieldUpdates, expect *string) error {
				got = expect
				if tc.hookErr != nil {
					return tc.hookErr
				}
				return orig(id, agent, dir, town, f, expect)
			}
			err := h.sling(slingBead, target)
			if tc.hookErr != nil {
				if !errors.Is(err, tc.hookErr) {
					t.Fatalf("sling error = %v, want %v", err, tc.hookErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("sling: %v", err)
			}
			if got == nil {
				t.Fatalf("hook expected assignee is nil, want pointer to %q", tc.want)
			}
			if *got != tc.want {
				t.Fatalf("hook expected assignee = %q, want %q", *got, tc.want)
			}
		})
	}
}
