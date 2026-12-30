package daemon

import (
	"slices"
	"testing"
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
