package cmd

import (
	"errors"
	"testing"
)

func TestSpecLandingGate(t *testing.T) {
	t.Parallel()
	held := "3 ready-to-land beads"
	ok := func(string) (string, error) { return held, nil }
	fail := func(string) (string, error) { return "", errors.New("bd list: refused\nmore") }
	notice := "gastown: cannot read the landing queue, dispatching without the limit: bd list: refused"
	tests := []struct {
		name             string
		hook             func(rig string) (string, error)
		labels           []string
		reasons, notices []string
		asked            int
	}{
		{"a held rig", ok, nil, []string{held, held}, []string{"", ""}, 1},
		{"a rework candidate", ok, []string{"sp:8", reworkLabel}, []string{""}, []string{""}, 0},
		{"a nil hook", nil, nil, []string{""}, []string{""}, 0},
		{"a failed read", fail, nil, []string{"", ""}, []string{notice, ""}, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			asked := 0
			gate := newSpecLandingGate(nil)
			if tc.hook != nil {
				gate = newSpecLandingGate(func(rig string) (string, error) { asked++; return tc.hook(rig) })
			}
			for i, want := range tc.reasons {
				if reason, got := gate.hold("gastown", tc.labels); reason != want || got != tc.notices[i] {
					t.Errorf("hold #%d = (%q, %q), want (%q, %q)", i, reason, got, want, tc.notices[i])
				}
			}
			if asked != tc.asked {
				t.Errorf("hook asked %d times, want %d", asked, tc.asked)
			}
		})
	}
}
