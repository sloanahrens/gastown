package daemon

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

// idleUnderHoldNow is the clock every idle-under-hold landing case reads at.
var idleUnderHoldNow = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

// appendIdleUnderHoldLanding writes one landing for rig at landed, and returns
// the rig's landings file.
func appendIdleUnderHoldLanding(t *testing.T, town, rig string, landed time.Time) *land.LandingsFile {
	t.Helper()
	f, err := land.RigLandingsFile(town, rig)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Append(land.LandingRecord{BeadID: "gt-a", LandedAt: landed}); err != nil {
		t.Fatalf("appending %s's landing: %v", rig, err)
	}
	return f
}

func TestIdleUnderHoldLastLanding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		rigs   []string
		at     []time.Time
		want   time.Time
		errRig string
	}{
		{"newest landing in the first rig", []string{"alpha", "beta"}, []time.Time{idleUnderHoldNow.Add(-5 * time.Minute), idleUnderHoldNow.Add(-20 * time.Minute)}, idleUnderHoldNow.Add(-5 * time.Minute), ""},
		{"newest landing in a later rig", []string{"alpha", "beta"}, []time.Time{idleUnderHoldNow.Add(-20 * time.Minute), idleUnderHoldNow.Add(-5 * time.Minute)}, idleUnderHoldNow.Add(-5 * time.Minute), ""},
		{"newest landing in the middle of three", []string{"alpha", "beta", "gamma"}, []time.Time{idleUnderHoldNow.Add(-20 * time.Minute), idleUnderHoldNow.Add(-5 * time.Minute), idleUnderHoldNow.Add(-30 * time.Minute)}, idleUnderHoldNow.Add(-5 * time.Minute), ""},
		{"landing outside the hour", []string{"alpha"}, []time.Time{idleUnderHoldNow.Add(-90 * time.Minute)}, time.Time{}, ""},
		{"record with no landed_at", []string{"alpha"}, []time.Time{{}}, time.Time{}, "alpha"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			for i, rig := range tc.rigs {
				appendIdleUnderHoldLanding(t, town, rig, tc.at[i])
			}
			got, err := idleUnderHoldLastLanding(town, tc.rigs, idleUnderHoldNow)
			if tc.errRig != "" {
				if !got.IsZero() || err == nil || !strings.Contains(err.Error(), tc.errRig) {
					t.Errorf("%s: idleUnderHoldLastLanding = %v, %v; want the zero time and an error naming %s", tc.name, got, err, tc.errRig)
				}
				return
			}
			if err != nil || !got.Equal(tc.want) {
				t.Errorf("%s: idleUnderHoldLastLanding = %v, %v; want %v, nil", tc.name, got, err, tc.want)
			}
		})
	}
}

func TestIdleUnderHoldLastLandingUnparsable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	f := appendIdleUnderHoldLanding(t, town, "alpha", idleUnderHoldNow.Add(-5*time.Minute))
	if err := os.WriteFile(f.Path, []byte("{not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := idleUnderHoldLastLanding(town, []string{"alpha"}, idleUnderHoldNow); err == nil || !strings.Contains(err.Error(), "alpha") {
		t.Errorf("unparsable line: err = %v, want one naming alpha", err)
	}
}

func TestIdleUnderHoldLastLandingUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	appendIdleUnderHoldLanding(t, town, "alpha", idleUnderHoldNow.Add(-5*time.Minute))
	f, err := land.RigLandingsFile(town, "beta")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.Path, f.Path); err != nil {
		t.Fatal(err)
	}
	got, err := idleUnderHoldLastLanding(town, []string{"alpha", "beta"}, idleUnderHoldNow)
	if !got.IsZero() || err == nil || !strings.Contains(err.Error(), "beta") {
		t.Errorf("idleUnderHoldLastLanding = %v, %v; want the zero time and an error naming beta", got, err)
	}
}

func TestIdleUnderHoldLastLandingInvalidRig(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	appendIdleUnderHoldLanding(t, town, "alpha", idleUnderHoldNow.Add(-5*time.Minute))
	got, err := idleUnderHoldLastLanding(town, []string{"alpha", "../beta"}, idleUnderHoldNow)
	if !got.IsZero() || err == nil || !strings.Contains(err.Error(), "../beta") {
		t.Errorf("idleUnderHoldLastLanding = %v, %v; want the zero time and an error naming ../beta", got, err)
	}
}
