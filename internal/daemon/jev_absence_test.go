package daemon

import (
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// TestDaemonHasNoJevScorecardStep holds that the retired scorecard refresh is
// gone from the daemon's heartbeat step list while jev-progress stays.
func TestDaemonHasNoJevScorecardStep(t *testing.T) {
	t.Parallel()
	names := make([]string, 0, len(heartbeatSteps))
	for _, s := range heartbeatSteps {
		names = append(names, s.name)
	}
	if !slices.Contains(names, "jev-progress") {
		t.Fatal("the heartbeat step list has no jev-progress step, so the absence check proves nothing")
	}
	if slices.Contains(names, "jev-scorecard") {
		t.Error("the daemon still runs a jev-scorecard heartbeat step")
	}
}

// TestRetiredJevScorecardPatrolReadsOff holds that the retired jev_scorecard
// patrol reads as off whether or not a file still carries its block.
func TestRetiredJevScorecardPatrolReadsOff(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  *DaemonPatrolConfig
	}{
		{name: "nil config"},
		{name: "enabled block", cfg: &DaemonPatrolConfig{Patrols: &config.PatrolsConfig{JevScorecard: &config.JevScorecardConfig{Enabled: true}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if IsPatrolEnabled(tc.cfg, "jev_scorecard") {
				t.Errorf("IsPatrolEnabled(%s, jev_scorecard) = true, want false", tc.name)
			}
		})
	}
}
