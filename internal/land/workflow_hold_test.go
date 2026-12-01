package land

import (
	"errors"
	"strings"
	"testing"
)

type workflowHoldRepo struct {
	Repo
	paths []string
	err   error
}

func (r *workflowHoldRepo) DiffNameOnly(_, _ string) ([]string, error) { return r.paths, r.err }

// TestWorkflowHold: a held .forgejo/ change is refused unless its branch is crew/ (gt-zjvcka).
func TestWorkflowHold(t *testing.T) {
	t.Parallel()
	work := Work{BeadID: "gt-abc", Branch: "polecat/furiosa/gt-abc", Head: "0123456789abcdef0123456789abcdef01234567"}
	cases := []struct {
		name, branch string
		paths        []string
		err          error
		refuse       bool
		names        []string
	}{
		{"gate workflow", work.Branch, []string{".forgejo/workflows/gate.yml"}, nil, true, []string{".forgejo/workflows/gate.yml", work.Branch, work.Head}},
		{"rework branch", "rework/x", []string{".forgejo/actions/setup/action.yml"}, nil, true, []string{".forgejo/actions/setup/action.yml", "rework/x"}},
		{"crew branch", "crew/overseer/gt-x", nil, errors.New("git diff: fatal: bad revision"), false, nil},
		{"no held path", work.Branch, []string{"internal/land/land.go", ".forgejo-notes.md"}, nil, false, nil},
		{"unreadable diff", work.Branch, nil, errors.New("git diff: fatal: bad revision"), true, []string{work.Branch, work.Head}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := work
			w.Branch = tc.branch
			g := &workflowHoldRepo{paths: tc.paths, err: tc.err}
			rej := (&Lander{}).workflowHoldRejection(g, "base", "merged", w)
			if !tc.refuse {
				if rej != nil {
					t.Fatalf("workflowHoldRejection = %+v, want nil", rej)
				}
				return
			}
			if rej == nil || rej.Kind != RejectPolicy || rej.Rework {
				t.Fatalf("workflowHoldRejection = %+v, want a non-rework %v refusal", rej, RejectPolicy)
			}
			for _, want := range tc.names {
				if !strings.Contains(rej.Reason, want) {
					t.Errorf("reason %q does not name %s", rej.Reason, want)
				}
			}
			if strings.Contains(rej.Reason, "bad revision") {
				t.Errorf("reason %q repeats the git error text", rej.Reason)
			}
		})
	}
}
