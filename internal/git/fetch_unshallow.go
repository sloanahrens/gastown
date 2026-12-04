package git

import "time"

// FetchUnshallow completes a shallow repository's history along one ref: it
// fetches remote's refspec with --unshallow, deepening only that refspec's
// history. Git refuses --unshallow on a complete repository, so a caller reads
// IsShallow first. timeout bounds the fetch and has no default here: the caller
// picks it. A timeout is returned as git's timeout error, naming the command.
func (g *Git) FetchUnshallow(remote, refspec string, timeout time.Duration) error {
	_, err := g.runWithTimeout(timeout, "fetch", "--unshallow", "--no-tags", remote, refspec)
	return err
}
