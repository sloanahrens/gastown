package sandbox

import (
	"bytes"
	"testing"
)

// renderRigSettingsEntry returns the seat's copy of the rig settings for spec.
func renderRigSettingsEntry(t *testing.T, spec SkeletonSpec) []byte {
	t.Helper()
	data, err := RenderSkeleton(spec)
	if err != nil {
		t.Fatalf("RenderSkeleton: %v", err)
	}
	return untar(t, data)["gt/gastown/settings/config.json"]
}

// TestSkeletonRigSettingsCarrySeatPresubmitCommand: a named pre-submit command
// lands under merge_queue; an unnamed one renders the zero value's bytes.
func TestSkeletonRigSettingsCarrySeatPresubmitCommand(t *testing.T) {
	t.Parallel()

	t.Run("named", func(t *testing.T) {
		t.Parallel()
		spec := fixtureSpec(t)
		spec.PresubmitCommand = "make presubmit"
		rig := decodeJSON(t, renderRigSettingsEntry(t, spec))
		if v := at(t, rig, "merge_queue", "seat_presubmit_command"); v != "make presubmit" {
			t.Errorf("seat_presubmit_command = %v, want %q", v, "make presubmit")
		}
	})

	t.Run("unnamed", func(t *testing.T) {
		t.Parallel()
		want := renderRigSettingsEntry(t, fixtureSpec(t))
		spec := fixtureSpec(t)
		spec.PresubmitCommand = ""
		got := renderRigSettingsEntry(t, spec)
		if !bytes.Equal(got, want) {
			t.Errorf("rig settings = %s, want the zero value's %s", got, want)
		}
		if v := at(t, decodeJSON(t, got), "merge_queue", "seat_presubmit_command"); v != nil {
			t.Errorf("seat_presubmit_command = %v, want no key", v)
		}
	})
}
