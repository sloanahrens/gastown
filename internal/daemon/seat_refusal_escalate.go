package daemon

import (
	"fmt"
	"strings"
	"time"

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

// commentUncheckedBoxes comments, as the patrol, each box still unticked on the
// bead with its tick command: the seat's ticks are not written. A bead already
// holding this submission's marker (head and submitted_at) gets no second comment.
func (h *patrolScanHost) commentUncheckedBoxes(beadID string, issue *beads.Issue, s *outbox.Submission) error {
	bd := h.recoveryBeads()
	marker := fmt.Sprintf("refused submission %s submitted_at %s", s.Head, s.SubmittedAt.UTC().Format(time.RFC3339))
	comments, err := bd.Comments(beadID)
	if err != nil {
		return fmt.Errorf("reading the comments on %s: %w", beadID, err)
	}
	for _, c := range comments {
		if strings.Contains(c.Text, marker) {
			return nil
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s, its unchecked boxes are still unticked on the bead:\n", marker)
	for _, item := range beads.AcceptanceItems(beads.AcceptanceText(issue)) {
		if item.Boxed && !item.Checked {
			fmt.Fprintf(&b, "- [ ] %s\n  tick: %s\n", item.Box, uncheckedTickCommand(beadID, item.Box))
		}
	}
	if err := bd.AddCommentAs(beadID, patrolscan.Actor, b.String()); err != nil {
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
