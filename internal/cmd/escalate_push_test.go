package cmd

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
)

const (
	escalatePushSeat    = "polecat/capable/gt-yxicfw"
	escalatePushHookOut = "hook: no pushes today"
	escalatePushGitErr  = "error: failed to push some refs"
)

type pushCall struct {
	remote, branch string
	force          bool
}

// fakePushGit is a hand-written escalatePushGit that records each push.
type fakePushGit struct {
	branch, defaultBranch string
	branchErr             error
	pushes                []pushCall
}

func (f *fakePushGit) CurrentBranch() (string, error) { return f.branch, f.branchErr }
func (f *fakePushGit) RemoteDefaultBranch() string    { return f.defaultBranch }
func (f *fakePushGit) Push(remote, branch string, force bool) error {
	f.pushes = append(f.pushes, pushCall{remote, branch, force})
	return nil
}

// pushExitErr is a runner's error for a git call that exited with a status.
type pushExitErr int

func (e pushExitErr) Error() string { return "exited" }
func (e pushExitErr) ExitCode() int { return int(e) }

// refusedPushGit is a real *git.Git whose pushes are refused as git refuses
// one: a pre-push hook's stdout, git's stderr, exit status 1. The seat's branch
// is answered for rev-parse; every other call answers nothing, so the default
// branch falls back to its own default.
func refusedPushGit(t *testing.T) *git.Git {
	return git.NewGitWithExec(t.TempDir(), func(c git.ExecCall) (string, string, error) {
		args := c.Args()
		switch {
		case args[0] == "push":
			return escalatePushHookOut, escalatePushGitErr, pushExitErr(1)
		case args[0] == "rev-parse" && args[1] == "--abbrev-ref":
			return escalatePushSeat, "", nil
		}
		return "", "", nil
	})
}

func TestPushEscalatedBranch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		g          escalatePushGit
		want       string // a substring of the answer; "" means the answer is empty
		wantPushes []pushCall
	}{
		{"pushed once", &fakePushGit{branch: escalatePushSeat, defaultBranch: "main"}, "", []pushCall{{"origin", escalatePushSeat, false}}},
		{"push refused", refusedPushGit(t), "git push of " + escalatePushSeat + " was refused (exit status 1)", nil},
		{"default branch", &fakePushGit{branch: "main", defaultBranch: "main"}, "", nil},
		{"unreadable branch", &fakePushGit{defaultBranch: "main", branchErr: errors.New("not a repo")}, "may exist only in the sandbox", nil},
		{"empty branch name", &fakePushGit{defaultBranch: "main"}, "may exist only in the sandbox", nil},
		{"detached HEAD", &fakePushGit{branch: "HEAD", defaultBranch: "main"}, "may exist only in the sandbox", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := pushEscalatedBranch(tt.g)
			if (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
				t.Errorf("answer = %q, want it to contain %q", got, tt.want)
			}
			for _, captured := range []string{escalatePushHookOut, escalatePushGitErr} {
				if strings.Contains(got, captured) {
					t.Errorf("answer %q carries captured git output %q", got, captured)
				}
			}
			if f, ok := tt.g.(*fakePushGit); ok && !reflect.DeepEqual(f.pushes, tt.wantPushes) {
				t.Errorf("pushes = %+v, want %+v", f.pushes, tt.wantPushes)
			}
		})
	}
}
