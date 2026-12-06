package cmd

import (
	"errors"
	"fmt"

	"github.com/steveyegge/gastown/internal/git"
)

// escalatePushGit is the git an escalation reads and pushes the seat's branch with.
type escalatePushGit interface {
	CurrentBranch() (string, error)
	RemoteDefaultBranch() string
	Push(remote, branch string, force bool) error
}

// escalatePushUnread is the line for a branch that cannot be named to push.
const escalatePushUnread = "the escalated branch could not be read, so its commits may exist only in the sandbox"

// pushEscalatedBranch pushes a file-mode seat's branch to origin before it
// escalates, so the sandbox is not the only copy of the seat's commits. It
// answers "" when the branch was pushed (never forced) or is the remote's
// default branch; otherwise it answers the line the escalation text carries.
func pushEscalatedBranch(g escalatePushGit) string {
	branch, err := g.CurrentBranch()
	if err != nil || branch == "" || branch == "HEAD" {
		return escalatePushUnread
	}
	if branch == g.RemoteDefaultBranch() {
		return ""
	}
	if err := g.Push("origin", branch, false); err != nil {
		return fmt.Sprintf("git push of %s was refused (%s)", branch, pushExitStatus(err))
	}
	return ""
}

// pushExitStatus is git's exit status for a failed push, read from the
// *git.GitError the push returns. It never reads the error's text: GitError
// and a push's error both render captured stdout or stderr, which the
// escalation line must not carry (gt-yxicfw).
func pushExitStatus(err error) string {
	var ge *git.GitError
	if errors.As(err, &ge) {
		var coded interface{ ExitCode() int }
		if errors.As(ge.Err, &coded) {
			return fmt.Sprintf("exit status %d", coded.ExitCode())
		}
	}
	return "no exit status"
}
