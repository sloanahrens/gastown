package daemon

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/outbox"
)

const seatTargetFetchTimeout, seatBranchFetchTimeout = git.RemoteQueryTimeout, git.RemoteQueryTimeout

// fetchSeatSubmission fetches a file-mode seat's submitted target, then its
// branch, from origin into the bare repository (gt-729r0q). s is a submission
// outbox.SubmissionProblem accepts; a failed fetch is returned wrapped with its ref.
func fetchSeatSubmission(g daemonGit, s *outbox.Submission) error {
	target := "refs/heads/" + s.Target
	if err := g.FetchRefspecWithTimeout("origin", "+"+target+":refs/remotes/origin/"+s.Target, seatTargetFetchTimeout); err != nil {
		return fmt.Errorf("fetch %s from origin: %w", target, err)
	}
	branch := "refs/heads/" + s.Branch
	if err := g.FetchRefspecWithTimeout("origin", branch, seatBranchFetchTimeout); err != nil {
		return fmt.Errorf("fetch %s from origin: %w", branch, err)
	}
	return nil
}
