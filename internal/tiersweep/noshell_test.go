package tiersweep

import (
	"reflect"
	"strings"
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

// TestShellTierIsRefused: the shell tier is gone, so naming it on the command
// line is refused as any unknown tier is: the unknown-tier line on stderr, the
// usage exit, no summary line and no command run.
func TestShellTierIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	code, stdout, stderr := r.run("shell")
	if code != UsageExit {
		t.Errorf("exit code = %d, want the usage exit %d (stderr %q)", code, UsageExit, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want no summary line for a refused tier", stdout)
	}
	const wantErr = "tier-sweep: unknown tier shell (want integration or race)"
	if !strings.Contains(stderr, wantErr) {
		t.Errorf("stderr = %q, want it to contain %q", stderr, wantErr)
	}
	if len(r.tier.calls) != 0 {
		t.Errorf("commands ran for a refused tier: %v", r.tier.calls)
	}
}
