package cmd

import "fmt"

// escalatePushGit is the git an escalation push reads and pushes from: doneSeatGit's three methods.
type escalatePushGit interface {
	CurrentBranch() (string, error)
	RemoteDefaultBranch() string
	Push(remote, branch string, force bool) error
}

// pushEscalatedBranch pushes a file-mode seat's branch to origin before it escalates.
// It answers "" when the branch was pushed (never forced) or is the remote's default
// branch, else the line the escalation text carries.
func pushEscalatedBranch(g escalatePushGit) string {
	const kept = "; the sandbox holds the only copy of its commits"
	branch, err := g.CurrentBranch()
	if err != nil {
		return fmt.Sprintf("the escalated branch could not be read (%v)%s", err, kept)
	}
	if branch == "" || branch == "HEAD" {
		return "the escalated branch could not be read (empty or detached)" + kept
	}
	if branch == g.RemoteDefaultBranch() {
		return ""
	}
	if err := g.Push("origin", branch, false); err != nil {
		return fmt.Sprintf("the escalated branch %s could not be pushed (%v)%s", branch, err, kept)
	}
	return ""
}
