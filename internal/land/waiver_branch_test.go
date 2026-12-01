package land

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

func TestIsCrewBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, branch string
		want         bool
	}{
		{"crew branch", "crew/overseer/gt-a", true},
		{"empty", "", false},
		{"prefix alone", "crew", false},
		{"nothing after crew/", "crew/", false},
		{"crew inside a longer segment", "crewx/a", false},
		{"full ref name", "refs/heads/crew/a", false},
		{"polecat branch containing crew/", "polecat/nux/crew/gt-a", false},
	} {
		if got := IsCrewBranch(tc.branch); got != tc.want {
			t.Errorf("%s: IsCrewBranch(%q) = %v, want %v", tc.name, tc.branch, got, tc.want)
		}
	}
}

// TestWaiverHonoured: a waiver counts only on a crew branch with label and note.
func TestWaiverHonoured(t *testing.T) {
	t.Parallel()
	head := "0123456789abcdef0123456789abcdef01234567"
	reviewed := &beads.Issue{Labels: []string{LabelOverseerReviewed}, Notes: FormatOverseerReviewedNote(head)}
	for _, tc := range []struct {
		name   string
		issue  *beads.Issue
		branch string
		want   bool
	}{
		{"label and note on a crew branch", reviewed, "crew/overseer/gt-a", true},
		{"label and note on a polecat branch", reviewed, "polecat/nux/gt-a", false},
		{"crew/ inside a polecat branch name", reviewed, "polecat/nux/crew/gt-a", false},
		{"crew branch with a note but no label", &beads.Issue{Notes: FormatOverseerReviewedNote(head)}, "crew/overseer/gt-a", false},
		{"crew branch with a note for another head", &beads.Issue{Labels: []string{LabelOverseerReviewed}, Notes: FormatOverseerReviewedNote("0123456789abcdef0123456789abcdef01234568")}, "crew/overseer/gt-a", false},
	} {
		if got := WaiverHonoured(tc.issue, tc.branch, head); got != tc.want {
			t.Errorf("%s: WaiverHonoured(%q) = %v, want %v", tc.name, tc.branch, got, tc.want)
		}
	}
}
