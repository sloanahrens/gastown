package cmd

import "testing"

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
