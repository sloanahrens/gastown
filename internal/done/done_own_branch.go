package done

import (
	"fmt"
	"strconv"
	"time"

	"github.com/steveyegge/gastown/internal/polecat"
)

// ownBranchGit is the subset of *git.Git that ownBranchFor needs.
type ownBranchGit interface {
	CheckoutNewBranch(name, startPoint string) error
}

// ownBranchFor returns the branch gt done pushes for a seat whose work sits on
// branch. The per-seat push rule refuses a push to a branch named for another
// seat, and so does a leased force-push over it, so a seat holding another
// seat's branch moves its work onto a branch of its own: a new branch at HEAD,
// named with the seat's own polecat name. The kept branch's ref is not touched
// (gt-k7juov). A branch that is the seat's own, does not parse as a polecat
// branch, or is empty of a polecat name is returned unchanged. An other-seat
// branch with no issue takes issue.
func ownBranchFor(g ownBranchGit, polecatName, branch, issue string, now func() time.Time) (string, error) {
	if polecatName == "" {
		return branch, nil
	}
	meta, ok := polecat.ParseBranchName(branch)
	if !ok || meta.Polecat == "" || meta.Polecat == polecatName {
		return branch, nil
	}
	if meta.Issue != "" {
		issue = meta.Issue
	}
	stamp := strconv.FormatInt(now().UnixMilli(), 36)
	own := polecat.FormatGeneratedBranchName(polecatName, issue, stamp)
	if err := g.CheckoutNewBranch(own, "HEAD"); err != nil {
		return "", fmt.Errorf("moving the work off %s onto its own branch %s: %w", branch, own, err)
	}
	return own, nil
}
