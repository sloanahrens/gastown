package cmd

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// TestNukedSeatSandboxIsRemoved: the removal runs once with the seat's session
// name, silently; a nil removal over a town with no sandbox record returns nil.
func TestNukedSeatSandboxIsRemoved(t *testing.T) {
	t.Parallel()
	const session = "gt-gastown-toast"
	var calls []string
	out := &bytes.Buffer{}
	err := removeNukedSeatSandbox(func(id string) error {
		calls = append(calls, id)
		return nil
	}, t.TempDir(), "gastown", "toast", session, false, false, out)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if len(calls) != 1 || calls[0] != session || out.Len() != 0 {
		t.Fatalf("calls = %q, output = %q; want exactly [%q] and no output", calls, out.String(), session)
	}
	if err := removeNukedSeatSandbox(nil, t.TempDir(), "gastown", "toast", session, false, false, out); err != nil {
		t.Fatalf("nil removal over a town with no sandbox record = %v, want nil", err)
	}
}

// TestNukedSeatSandboxRefusal: a refused removal stops the nuke unless --force
// and --acknowledge-unpreserved are both given; with both the nuke proceeds and
// names the session and cause it left behind.
func TestNukedSeatSandboxRefusal(t *testing.T) {
	t.Parallel()
	const session = "gt-gastown-toast"
	cause := errors.New("its push was refused")
	cases := []struct {
		name       string
		force, ack bool
		blocked    bool
	}{
		{"no override", false, false, true},
		{"--force alone", true, false, true},
		{"--acknowledge-unpreserved alone", false, true, true},
		{"--force with --acknowledge-unpreserved", true, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := &bytes.Buffer{}
			err := removeNukedSeatSandbox(func(string) error { return cause },
				t.TempDir(), "gastown", "toast", session, tc.force, tc.ack, out)
			if !tc.blocked {
				if err != nil {
					t.Fatalf("err = %v, want nil under the override", err)
				}
				for _, want := range []string{session, cause.Error()} {
					if !strings.Contains(out.String(), want) {
						t.Errorf("output %q must name %q", out.String(), want)
					}
				}
				return
			}
			if err == nil {
				t.Fatal("err = nil, want the removal refused")
			}
			for _, want := range []string{"gastown/toast", cause.Error()} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q must name %q", err, want)
				}
			}
		})
	}
}
