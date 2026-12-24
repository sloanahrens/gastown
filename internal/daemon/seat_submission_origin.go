package daemon

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/rig"
)

// seatSubmissionOrigin is origin's answer for a seat's submitted branch, with
// the host's revert recheck applied once seatTipIsSubmitted shows the tip is
// the submission (gt-kgj101). A submission for a closed bead is refused before
// the fetch, so no ready block or label reaches the closed bead (gt-brruj8). A
// submission whose boxes are still unchecked after the seat's ticks is refused
// the same way, before the fetch (gt-cg4ly6); so is a rework submission whose
// head its rejection names (gt-2308ik). A failed fetch goes in Err, which
// keeps the seat for a later pass, so no detection runs.
func (h *patrolScanHost) seatSubmissionOrigin(rig string, issue *beads.Issue, r outbox.Result) outbox.OriginTip {
	tip := h.submissionOrigin(rig, r)
	if r.Submission != nil && issue != nil && issue.Status == string(beads.StatusClosed) && tip.Err == nil {
		tip.Refusal = fmt.Sprintf("bead %s is closed, so its submission is not accepted", issue.ID)
		return tip
	}
	if r.Submission != nil && issue != nil && tip.Err == nil {
		if unchecked := outbox.UncheckedAfterTicks(beads.AcceptanceText(issue), r); len(unchecked) > 0 {
			tip.Refusal = fmt.Sprintf("bead %s has %d unchecked acceptance criteria after the seat's ticks, so its submission is not accepted: %s", issue.ID, len(unchecked), strings.Join(unchecked, "; "))
			tip.Unchecked = true
			return tip
		}
	}
	if !seatTipIsSubmitted(r, tip) {
		return tip
	}
	if refusal, unchanged := done.ReworkUnchangedHeadMessage(issue, tip.Head); unchanged {
		tip.Refusal = refusal
		return tip
	}
	g := h.d.gitAt(constants.RigBareRepoPath(filepath.Join(h.town(), rig)))
	if err := h.seatFetch(rig, g, r.Submission); err != nil {
		tip.Err = err
		return tip
	}
	head := tip.Head
	target := "refs/remotes/origin/" + r.Submission.Target
	tip.Refusal = seatRevertRecheck(func() (git.RevertReport, error) {
		return git.DetectRevertedMergesFrom(g, target, head, head)
	}, issue, g, target, func(note string) { h.d.logger.Printf("seat_submission: %s: revert check of %s: %s", rig, target, note) })
	if tip.Refusal == "" {
		tip.Refusal = seatFollowupBudget(g, filepath.Join(h.town(), rig), issue, target, head)
	}
	return tip
}

// seatFollowupBudget refuses a follow-up bead's seat submission over the rig's
// diff budget (gt-teuqaf). It reads the fetched head as the host's gt done
// reads HEAD, and loads the rig's config the way the host does: a config that
// does not decode is warned about once and the budget falls back as it does there.
func seatFollowupBudget(g done.FollowupBudgetGit, rigPath string, issue *beads.Issue, target, head string) string {
	cfg, cfgErr := rig.LoadRigConfigIfPresent(rigPath)
	if cfgErr != nil {
		rig.WarnRigConfigOnce(rigPath, cfgErr)
	}
	if err := done.FollowupBudgetCheck(g, issue, target, head, cfg); err != nil {
		return err.Error()
	}
	return ""
}

// seatFetch fetches the submission's refs under the rig's lander lock (gt-a6l4dc).
func (h *patrolScanHost) seatFetch(rig string, g daemonGit, s *outbox.Submission) error {
	return h.d.underRigGitLock(rig, func() error { return fetchSeatSubmission(g, s) })
}

// underRigGitLock runs fn under the rig's lander lock (gt-h6epz6), or directly when the rig's
// landing worker has stored none. It takes no other lock and never stores or deletes one. The
// lock is not reentrant: a caller already inside WithGitLock must not call this, or it deadlocks.
func (d *Daemon) underRigGitLock(rig string, fn func() error) error {
	lock, ok := d.rigGitLocks.Load(rig)
	if !ok {
		return fn()
	}
	return lock.(func(func() error) error)(fn)
}
