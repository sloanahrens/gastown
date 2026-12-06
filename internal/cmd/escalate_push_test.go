package cmd

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
)

type pushCall struct {
	remote, branch string
	force          bool
}

type fakeEscalatePushGit struct {
	branch, defaultBranch string
	branchErr, pushErr    error
	pushes                []pushCall
}

func (f *fakeEscalatePushGit) CurrentBranch() (string, error) { return f.branch, f.branchErr }
func (f *fakeEscalatePushGit) RemoteDefaultBranch() string    { return f.defaultBranch }
func (f *fakeEscalatePushGit) Push(remote, branch string, force bool) error {
	f.pushes = append(f.pushes, pushCall{remote, branch, force})
	return f.pushErr
}

func TestPushEscalatedBranch(t *testing.T) {
	t.Parallel()
	const seat = "polecat/capable/gt-yxicfw"
	const hook = "hook: no pushes today"
	// A refused push's message carries the pre-push hook's captured stdout and
	// unwraps to the *git.GitError holding git's own summary, as git.Push's does.
	refused := errors.Join(&git.GitError{Command: "push", Stderr: "error: failed to push some refs"}, errors.New(hook))
	tests := []struct {
		name       string
		g          *fakeEscalatePushGit
		want       []string
		wantPushes []pushCall
	}{
		{"pushed once", &fakeEscalatePushGit{branch: seat, defaultBranch: "main"}, nil, []pushCall{{"origin", seat, false}}},
		{"push refused", &fakeEscalatePushGit{branch: seat, defaultBranch: "main", pushErr: refused}, []string{seat, "failed to push some refs", "only copy"}, []pushCall{{"origin", seat, false}}},
		{"default branch", &fakeEscalatePushGit{branch: "main", defaultBranch: "main"}, nil, nil},
		{"unreadable branch", &fakeEscalatePushGit{defaultBranch: "main", branchErr: errors.New("not a repo")}, []string{"could not be read", "not a repo"}, nil},
		{"empty branch name", &fakeEscalatePushGit{defaultBranch: "main"}, []string{"could not be read"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := pushEscalatedBranch(tt.g)
			if tt.want == nil && got != "" {
				t.Errorf("answer = %q, want empty", got)
			}
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("answer %q lacks %q", got, want)
				}
			}
			if strings.Contains(got, hook) {
				t.Errorf("answer %q repeats the hook's captured stdout", got)
			}
			if !reflect.DeepEqual(tt.g.pushes, tt.wantPushes) {
				t.Errorf("pushes = %+v, want %+v", tt.g.pushes, tt.wantPushes)
			}
		})
	}
}
