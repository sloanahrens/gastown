package scorecard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// TestTownNotesReadsAMissingRigAsNotFound checks that a rig with no beads
// directory reads as not found, for a bead, and opens no store, so the read
// never falls back to whatever beads database the working directory holds.
func TestTownNotesReadsAMissingRigAsNotFound(t *testing.T) {
	t.Parallel()
	tn := &townNotes{town: t.TempDir(), stores: map[string]*beads.Beads{}}
	_, err := tn.Show("gastown", "gt-gone")
	if !errors.Is(err, beads.ErrNotFound) {
		t.Fatalf("Show of a rig with no beads directory = %v, want not found", err)
	}
	if len(tn.stores) != 0 {
		t.Errorf("a rig with no beads directory opened %d store(s)", len(tn.stores))
	}
}

// TestTownNotesFailurePaths drives the three failure paths of the bead-store
// reader: Notes and ShowAll propagate a missing rig's error, and Show refuses
// a beads path whose stat fails with something other than not-found.
func TestTownNotesFailurePaths(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	tn := &townNotes{town: town, stores: map[string]*beads.Beads{}}

	notes, err := tn.Notes("gastown", "gt-a")
	if notes != "" || !errors.Is(err, beads.ErrNotFound) {
		t.Errorf("Notes of a rig with no beads directory = %q, %v; want empty notes and not found", notes, err)
	}

	if got, err := tn.ShowAll("gastown", []string{"gt-a"}); got != nil || !errors.Is(err, errNoRigBeads) {
		t.Errorf("ShowAll of a rig with no beads directory = %v, %v; want a nil map and errNoRigBeads", got, err)
	}

	if err := os.WriteFile(filepath.Join(town, "gastown"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = tn.Show("gastown", "gt-a")
	if err == nil {
		t.Fatal("Show succeeded on a beads path that is not a directory")
	}
	if errors.Is(err, beads.ErrNotFound) {
		t.Errorf("Show on an unreadable beads directory = %v, want an error other than not found", err)
	}
	if len(tn.stores) != 0 {
		t.Errorf("the failed reads opened %d store(s), want none", len(tn.stores))
	}
}
