package daemon

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/git"
)

// TestSeatRevertRecheck (gt-5iig45): each row is one case. The answer is "" only
// when nothing reverted or the labeled bead names every reverted path.
func TestSeatRevertRecheck(t *testing.T) {
	t.Parallel()
	const a, b, label = "internal/old/a.go", "internal/old/b.go", "deletes-by-spec"
	const named, someOnly = "Delete internal/old/a.go and internal/old/b.go.", "Delete internal/old/a.go."
	const refusedAcross = "submitted branch reverts merged work the bead does not waive, across "
	both := git.RevertReport{Reverted: []git.RevertedMerge{{Commit: "abc1234", Paths: []string{a, b}}}}
	bead := func(desc string, labels ...string) *beads.Issue {
		return &beads.Issue{Description: desc, Labels: labels}
	}
	cases := []struct {
		name   string
		report git.RevertReport
		err    error
		issue  *beads.Issue
		want   string
	}{
		{"nothing reverted", git.RevertReport{}, nil, bead(named, label), ""},
		{"labeled, names every path", both, nil, bead(named, label), ""},
		{"labeled, names some", both, nil, bead(someOnly, label), refusedAcross + "1 path(s): " + b},
		{"unlabeled, names every path", both, nil, bead(named), refusedAcross + "2 path(s): " + a + ", " + b},
		{"detection error", git.RevertReport{}, errors.New("git merge-base failed"), bead(named, label),
			"the revert check could not run, so the branch is refused: git merge-base failed"},
		{"nil issue", both, nil, nil, refusedAcross + "2 path(s): " + a + ", " + b},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := seatRevertRecheck(func() (git.RevertReport, error) { return tc.report, tc.err }, tc.issue)
			if got != tc.want {
				t.Errorf("seatRevertRecheck() = %q, want %q", got, tc.want)
			}
		})
	}
}
