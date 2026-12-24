package daemon

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// TestRejectedHookStale pins which hooked beads a landing rejection left
// behind (gt-x9mfd1): open, unassigned, rework-labeled beads, and beads closed
// through the no-changes route whatever their assignee (gt-isz1lu).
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
		{"closed no-changes unassigned", &beads.Issue{Status: "closed", CloseReason: "no-changes: nothing to implement"}, true},
		{"closed no-changes assigned", &beads.Issue{Status: "closed", Assignee: "gastown/polecats/capable", CloseReason: "no-changes: already fixed"}, true},
		{"closed another reason", &beads.Issue{Status: "closed", CloseReason: "egret"}, false},
		{"open with no-changes reason", &beads.Issue{Status: "open", CloseReason: "no-changes: not closed"}, false},
		{"nil issue", nil, false},
	} {
		if got := rejectedHookStale(tc.issue); got != tc.want {
			t.Errorf("%s: rejectedHookStale = %v, want %v", tc.name, got, tc.want)
		}
	}
}
