package daemon

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// TestRejectedHookStale pins which hooked beads a landing rejection left
// behind (gt-x9mfd1): only open, unassigned, rework-labelled beads count.
func TestRejectedHookStale(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		issue *beads.Issue
		want  bool
	}{
		{"open unassigned rework", &beads.Issue{Status: "open", Labels: []string{land.LabelRework}}, true},
		{"open unassigned needs-overseer", &beads.Issue{Status: "open", Labels: []string{land.LabelNeedsOverseer}}, true},
		{"hooked with rework", &beads.Issue{Status: "hooked", Labels: []string{land.LabelRework}}, false},
		{"open assigned with rework", &beads.Issue{Status: "open", Assignee: "slit", Labels: []string{land.LabelRework}}, false},
		{"open unassigned without rework label", &beads.Issue{Status: "open"}, false},
		{"closed with rework", &beads.Issue{Status: "closed", Labels: []string{land.LabelRework}}, false},
		{"nil issue", nil, false},
	} {
		if got := rejectedHookStale(tc.issue); got != tc.want {
			t.Errorf("%s: rejectedHookStale = %v, want %v", tc.name, got, tc.want)
		}
	}
}
