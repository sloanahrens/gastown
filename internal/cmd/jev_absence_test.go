package cmd

import (
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/daemon"
)

// TestJevHasNoScorecardCommandAndKeepsSpendAndRequests holds that the retired
// scorecard subcommand is gone while spend and requests stay.
//
//testpolicy:allow parallel — it reads the shared cobra tree, whose first Commands() call sorts it in place.
func TestJevHasNoScorecardCommandAndKeepsSpendAndRequests(t *testing.T) {
	names := map[string]bool{}
	for _, sub := range jevCmd.Commands() {
		names[sub.Name()] = true
	}
	if names["scorecard"] {
		t.Fatal("gt jev still registers the retired scorecard subcommand")
	}
	for _, keep := range []string{"spend", "requests"} {
		if !names[keep] {
			t.Errorf("gt jev no longer registers %q", keep)
		}
	}
}

// TestDaemonHasNoJevScorecardStep holds that the retired scorecard refresh is
// gone from the daemon's heartbeat step list.
func TestDaemonHasNoJevScorecardStep(t *testing.T) {
	t.Parallel()
	steps := daemon.HeartbeatStepNames()
	if !slices.Contains(steps, "jev-progress") {
		t.Fatal("the heartbeat step list has no jev-progress step, so the absence check proves nothing")
	}
	if slices.Contains(steps, "jev-scorecard") {
		t.Error("the daemon still runs a jev-scorecard heartbeat step")
	}
}
