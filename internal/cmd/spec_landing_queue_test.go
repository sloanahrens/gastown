package cmd

import (
	"path/filepath"
	"slices"
	"testing"
)

// TestSpecLandingHold is gt-3oiyx8: the tick's hook holds a rig over its
// limit naming the count and the limit, counts the queue read once on the
// tick's ledger, and leaves a rig with no limit empty without ever building
// its lister.
func TestSpecLandingHold(t *testing.T) {
	t.Parallel()
	townRoot, rigName := backpressureTown(t, 8)
	lister := &fakeDispatchMRLister{mrs: readyMRs(9)}
	var asked []string
	reads := newSpecTickReads()
	hook := specLandingHold(townRoot, reads, func(rigPath string) dispatchMRLister {
		asked = append(asked, rigPath)
		return lister
	})

	got, err := hook(rigName)
	if want := "gastown has 9 beads waiting to land (> 8)"; err != nil || got != want {
		t.Fatalf("hook(%s) = %q, %v; want %q", rigName, got, err, want)
	}
	if want := []string{filepath.Join(townRoot, rigName)}; len(lister.calls) != 1 || reads.Calls() != 1 || !slices.Equal(asked, want) {
		t.Errorf("gastown: %d reads, %d counted, lister for %v; want 1, 1, %v", len(lister.calls), reads.Calls(), asked, want)
	}

	if got, err := hook("devops"); err != nil || got != "" {
		t.Errorf("hook(devops) = %q, %v; want empty with no limit", got, err)
	}
	if len(asked) != 1 || len(lister.calls) != 1 || reads.Calls() != 1 {
		t.Errorf("devops built a lister or read the queue: lister for %v, %d reads, %d counted", asked, len(lister.calls), reads.Calls())
	}
}
