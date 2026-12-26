package daemon

import "fmt"

// seatOversizeGit is the one method the seat size count needs; a handle without it is refused, never counted zero.
type seatOversizeGit interface {
	AddedLinesBetween(base, head string) (int, error)
}

// seatAddedLines counts the lines a sandbox seat's head adds over its landing target (gt-d8k8ol).
func seatAddedLines(g daemonGit, target, head string) (int, error) {
	c, ok := g.(seatOversizeGit)
	if !ok {
		return 0, fmt.Errorf("git handle %T has no AddedLinesBetween method", g)
	}
	return c.AddedLinesBetween("refs/remotes/origin/"+target, head)
}
