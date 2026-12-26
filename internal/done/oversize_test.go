package done

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// TestOverSizeMark covers the 300/301 boundary, comment before label, the already-labeled skip, and a failed count, comment and label write.
func TestOverSizeMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fail, warn string
		count            func() (int, error)
		labels           []string
		comment, labeled bool
	}{
		{"300 writes nothing", "", "", func() (int, error) { return 300, nil }, nil, false, false},
		{"301 comments then labels", "", "", func() (int, error) { return 301, nil }, nil, true, true},
		{"already labeled gets neither", "", "", func() (int, error) { return 301, nil }, []string{overSizeLabel}, false, true},
		{"failed count warns count", "", "count failed", func() (int, error) { return 0, errors.New("git failed") }, nil, false, false},
		{"failed comment warns comment, no label", "comment", "comment failed", func() (int, error) { return 301, nil }, nil, false, false},
		{"failed label warns label", "label", "label failed", func() (int, error) { return 301, nil }, nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := beadsfake.New(beadsfake.WithPrefix("bd"))
			fake.Seed(beads.Issue{ID: "bd-1", Title: "the work", Type: "task", Labels: tc.labels})
			bd := beads.Client(fake)
			if tc.fail == "comment" {
				bd = failCommentBD{Client: fake}
			} else if tc.fail == "label" {
				bd = &failingBD{Client: fake, updateErr: errors.New("store refused the label")}
			}
			var out strings.Builder
			MarkOverSize(bd, "bd-1", "gastown/nux", tc.labels, tc.count, &out)
			if tc.warn == "" && out.Len() != 0 || tc.warn != "" && (!strings.Contains(out.String(), "warning") || !strings.Contains(out.String(), tc.warn) || strings.Count(out.String(), "\n") != 1) {
				t.Errorf("warnings = %q, want %q", out.String(), tc.warn)
			}
			comments, cerr := fake.Comments("bd-1")
			issue, ierr := fake.Show("bd-1")
			must(t, cerr)
			must(t, ierr)
			if (len(comments) == 1) != tc.comment {
				t.Fatalf("comments = %v, want comment=%v", comments, tc.comment)
			}
			if tc.comment {
				c := comments[0]
				if c.Author != "gastown/nux" || !strings.Contains(c.Text, "301") || !strings.Contains(c.Text, "300") || !strings.Contains(c.Text, "lock files") || tc.labeled && c.CreatedAt >= issue.UpdatedAt {
					t.Errorf("comment = %+v after update %q, want author naming 301, 300, lock files, before the label", c, issue.UpdatedAt)
				}
			}
			if got := beads.HasLabel(issue, overSizeLabel); got != tc.labeled {
				t.Errorf("over-300-lines label = %v, want %v (labels %v)", got, tc.labeled, issue.Labels)
			}
		})
	}
}
