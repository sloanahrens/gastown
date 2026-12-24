package daemon

import (
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/patrolscan"
)

// escalateSeatRefusal raises the escalation for the host's refusal of a seat's
// submission. origin's own refusals carry no Refusal text, so they raise nothing
// (gt-ezxl3r). An unchecked-boxes refusal also comments on the bead (gt-yb4nf2).
func (h *patrolScanHost) escalateSeatRefusal(beadID, actor string, issue *beads.Issue, r outbox.Result, tip outbox.OriginTip) error {
	if tip.Refusal == "" {
		return nil
	}
	if err := h.seatEndEscalate(beadID, actor, tip.Refusal); err != nil {
		return err
	}
	if tip.Unchecked && r.Submission != nil {
		return h.commentUncheckedBoxes(beadID, issue, r.Submission)
	}
	return nil
}

// uncheckedReadAndBuild is the sentence the unchecked-boxes comment carries: the
// bead changed under the seat, so it reads its task again and ticks each box
// whose work its branch already holds (gt-yb4nf2).
const uncheckedReadAndBuild = "The bead changed after your check. Read TASK.md again, build what each box below names if your branch lacks it, then tick it; never tick a box for work that is not there."

// commentUncheckedBoxes comments, as the patrol, each box still unticked on the
// bead with its tick command: the seat's ticks are not written. A bead with no
// box left unticked gets none, and a bead already holding a comment with this
// text gets no second one.
func (h *patrolScanHost) commentUncheckedBoxes(beadID string, issue *beads.Issue, s *outbox.Submission) error {
	var unticked []beads.AcceptanceItem
	for _, item := range beads.AcceptanceItems(beads.AcceptanceText(issue)) {
		if item.Boxed && !item.Checked {
			unticked = append(unticked, item)
		}
	}
	if len(unticked) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "refused submission head %s\n%s\n", s.Head, uncheckedReadAndBuild)
	for _, item := range unticked {
		fmt.Fprintf(&b, "- [ ] %s\n  tick: %s\n", item.Box, uncheckedTickCommand(beadID, item.Box))
	}
	text := b.String()
	bd := h.recoveryBeads()
	comments, err := bd.Comments(beadID)
	if err != nil {
		return fmt.Errorf("reading the comments on %s: %w", beadID, err)
	}
	for _, c := range comments {
		if c.Text == text {
			return nil
		}
	}
	if err := bd.AddCommentAs(beadID, patrolscan.Actor, text); err != nil {
		return fmt.Errorf("commenting the unchecked boxes on %s: %w", beadID, err)
	}
	return nil
}

// uncheckedTickCommand is the gt bead tick command for one box, its text in
// double quotes with the characters a shell reads inside them escaped.
func uncheckedTickCommand(beadID, box string) string {
	quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`")
	return "gt bead tick " + beadID + ` "` + quote.Replace(box) + `"`
}
