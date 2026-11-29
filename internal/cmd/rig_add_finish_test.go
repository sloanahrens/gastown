package cmd

import (
	"errors"
	"strings"
	"testing"
)

func TestRigAddFinish(t *testing.T) {
	t.Parallel()
	cause := errors.New("bd create refused")

	t.Run("no identity error finishes nil", func(t *testing.T) {
		t.Parallel()
		if err := rigAddFinish("gastown", "gt-rig-gastown", nil); err != nil {
			t.Errorf("rigAddFinish(no error) = %v, want nil so a created bead leaves the command successful", err)
		}
	})

	t.Run("identity error names the rig, the bead and the doctor fix", func(t *testing.T) {
		t.Parallel()
		err := rigAddFinish("gastown", "gt-rig-gastown", cause)
		if !errors.Is(err, cause) {
			t.Fatalf("rigAddFinish(%v) = %v, want an error wrapping the bead failure", cause, err)
		}
		for _, want := range []string{"rig gastown", "gt-rig-gastown", "gt doctor fix rig-beads-exist"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("rigAddFinish() = %q, want it to name %q", err, want)
			}
		}
	})
}
