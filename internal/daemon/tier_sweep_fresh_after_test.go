package daemon

import (
	"testing"
	"time"
)

func TestTierSweepFreshAfterFor(t *testing.T) {
	t.Parallel()
	lastRun := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	full := tierSweepState{LastRun: lastRun, LastSHA: "abc123"}
	tests := []struct {
		name  string
		state tierSweepState
		sha   string
		reuse bool
		want  time.Time
	}{
		{"row 1: a full record at the same tip returns its LastRun", full, "abc123", false, lastRun},
		{"row 2: a new tip returns the zero time", full, "def456", false, time.Time{}},
		{"row 3: an empty sha returns the zero time even with an empty LastSHA", tierSweepState{LastRun: lastRun}, "", false, time.Time{}},
		{"row 4: a partial record returns the zero time", tierSweepState{LastRun: lastRun, LastSHA: "abc123", Partial: true}, "abc123", false, time.Time{}},
		{"row 5: a zero LastRun returns the zero time", tierSweepState{LastSHA: "abc123"}, "abc123", false, time.Time{}},
		{"row 6: reuse true returns the zero time", full, "abc123", true, time.Time{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tierSweepFreshAfterFor(tc.state, tc.sha, tc.reuse); !got.Equal(tc.want) {
				t.Errorf("tierSweepFreshAfterFor = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTierSweepReuseFinishedResult(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		config *DaemonPatrolConfig
		want   bool
	}{
		{"row 1: the key set reads true", &DaemonPatrolConfig{Patrols: &PatrolsConfig{TierSweep: &TierSweepConfig{ReuseFinishedResult: true}}}, true},
		{"row 2: the key unset reads false", &DaemonPatrolConfig{Patrols: &PatrolsConfig{TierSweep: &TierSweepConfig{}}}, false},
		{"row 3: a nil config reads false", nil, false},
		{"row 4: a nil tier_sweep block reads false", &DaemonPatrolConfig{Patrols: &PatrolsConfig{}}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tierSweepReuseFinishedResult(tc.config); got != tc.want {
				t.Errorf("tierSweepReuseFinishedResult = %t, want %t", got, tc.want)
			}
		})
	}
}
