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

// pushEscalatedBranch pushes a file-mode seat's branch to origin before it
// escalates, so the sandbox is not the only copy of the seat's commits. It
// answers "" when the branch was pushed (never forced) or is the remote's
// default branch; otherwise it answers the line the escalation text carries.
func pushEscalatedBranch(g escalatePushGit) string {
	branch, err := g.CurrentBranch()
	if err != nil {
		return fmt.Sprintf("the escalated branch could not be read (%v)", err)
	}
	if branch == "" || branch == "HEAD" {
		return "the escalated branch could not be read (empty or detached)"
	}
	if branch == g.RemoteDefaultBranch() {
		return ""
	}
	if err := g.Push("origin", branch, false); err != nil {
		return fmt.Sprintf("the escalated branch %s could not be pushed (%s); the sandbox holds the only copy of its commits", branch, pushErrorText(err))
	}
	return ""
}

// pushErrorText is the error's message alone, dropping a refused push's
// captured stdout, which the escalation line must not repeat (gt-yxicfw).
func pushErrorText(err error) string {
	var ge *git.GitError
	if errors.As(err, &ge) {
		return ge.Error()
	}
	return err.Error()
}
