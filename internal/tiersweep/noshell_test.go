package tiersweep

import (
	"reflect"
	"testing"
)

// TestDefaultTiersAreIntegrationAndRace: a tier-sweep command line naming no
// tier runs integration and race, in that order, and no shell tier.
func TestDefaultTiersAreIntegrationAndRace(t *testing.T) {
	t.Parallel()
	f := &fakeHost{tmpDir: madeDir}
	opts, err := ParseOptions(nil, f.host())
	if err != nil {
		t.Fatalf("ParseOptions(nil): %v", err)
	}
	want := []string{TierIntegration, TierRace}
	if !reflect.DeepEqual(opts.Tiers, want) {
		t.Errorf("Tiers = %q, want %q", opts.Tiers, want)
	}
}
