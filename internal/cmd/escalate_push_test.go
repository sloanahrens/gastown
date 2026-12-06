package cmd

import (
	"errors"
	"reflect"
	"strings"
	"testing"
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
	tests := []struct {
		name       string
		g          *fakeEscalatePushGit
		wantLine   []string // substrings of the answer; nil means the answer is ""
		wantPushes []pushCall
	}{
		{"pushed once without force", &fakeEscalatePushGit{branch: seat, defaultBranch: "main"}, nil, []pushCall{{"origin", seat, false}}},
		{"push refused", &fakeEscalatePushGit{branch: seat, defaultBranch: "main", pushErr: errors.New("rejected")}, []string{seat, "rejected", "only copy"}, []pushCall{{"origin", seat, false}}},
		{"default branch", &fakeEscalatePushGit{branch: "main", defaultBranch: "main"}, nil, nil},
		{"unreadable branch", &fakeEscalatePushGit{defaultBranch: "main", branchErr: errors.New("not a repo")}, []string{"could not be read", "not a repo"}, nil},
		{"empty branch name", &fakeEscalatePushGit{defaultBranch: "main"}, []string{"could not be read", "only copy"}, nil},
		{"detached HEAD", &fakeEscalatePushGit{branch: "HEAD", defaultBranch: "main"}, []string{"could not be read", "only copy"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := pushEscalatedBranch(tt.g)
			if tt.wantLine == nil && got != "" {
				t.Errorf("answer = %q, want \"\"", got)
			}
			for _, want := range tt.wantLine {
				if !strings.Contains(got, want) {
					t.Errorf("answer %q lacks %q", got, want)
				}
			}
			if !reflect.DeepEqual(tt.g.pushes, tt.wantPushes) {
				t.Errorf("pushes = %+v, want %+v", tt.g.pushes, tt.wantPushes)
			}
		})
	}
}
