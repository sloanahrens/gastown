package daemon

import (
	"path/filepath"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/outbox"
)

// seatSubmissionOrigin is origin's answer for a seat's submitted branch, with
// the host's revert recheck applied once seatTipIsSubmitted shows the tip is
// the submission (gt-kgj101). A failed fetch goes in Err, which keeps the seat
// for a later pass, so no detection runs.
func (h *patrolScanHost) seatSubmissionOrigin(rig string, issue *beads.Issue, r outbox.Result) outbox.OriginTip {
	tip := h.submissionOrigin(rig, r)
	if !seatTipIsSubmitted(r, tip) {
		return tip
	}
	g := h.d.gitAt(constants.RigBareRepoPath(filepath.Join(h.town(), rig)))
	if err := fetchSeatSubmission(g, r.Submission); err != nil {
		tip.Err = err
		return tip
	}
	head := tip.Head
	target := "refs/remotes/origin/" + r.Submission.Target
	tip.Refusal = seatRevertRecheck(func() (git.RevertReport, error) {
		return git.DetectRevertedMergesFrom(g, target, head, head)
	}, issue, g, target)
	return tip
}
