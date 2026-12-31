package cmd

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// The loaded Spec carries the added-line count of the newest rejection block
// when that block names a kept branch, and zero when it names none.
func TestSpecKeptBranchAdded(t *testing.T) {
	t.Parallel()
	note := func(attempt int, branch string, added int) string {
		return land.FormatRejectionNote(land.RejectionNote{Attempt: attempt, Reason: "over size", Branch: branch, AddedLines: added})
	}
	cases := []struct {
		name  string
		notes string
		want  int
	}{
		{"a named branch carries its count", note(1, "polecat/nux/gt-1", 400), 400},
		{"the newest block wins", note(1, "polecat/nux/gt-1", 200) + "\n" + note(2, "polecat/nux/gt-1", 401), 401},
		{"a newest block with no branch reads zero", note(1, "polecat/nux/gt-1", 400) + "\n" + note(2, "", 250), 0},
		{"a branch with no count reads zero", note(1, "polecat/nux/gt-1", 0), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := &beads.Issue{ID: "gt-1", Notes: tc.notes}
			if got := specFromIssue(issue).KeptBranchAdded; got != tc.want {
				t.Errorf("KeptBranchAdded = %d, want %d", got, tc.want)
			}
		})
	}
}
