package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/patrolscan"
)

// escalateSeatRefusal raises the escalation for the host's refusal of a seat's
// submission. origin's own refusals carry no Refusal text, so they raise nothing
// (gt-ezxl3r). An unchecked-boxes refusal also comments on the bead (gt-yb4nf2),
// and when the bead still holds unticked boxes it is handed back to the seat, not
// escalated: the seat is resumed once (gt-ynp95h).
func (h *patrolScanHost) escalateSeatRefusal(beadID, actor string, issue *beads.Issue, r outbox.Result, tip outbox.OriginTip) error {
	if tip.Refusal == "" {
		return nil
	}
	if !tip.Unchecked || r.Submission == nil {
		return h.seatEndEscalate(beadID, actor, tip.Refusal)
	}
	// The comment runs first: a failed step is returned and the pass runs again,
	// and a comment written after the hand-back record would be lost on that retry.
	if err := h.commentUncheckedBoxes(beadID, issue, r.Submission); err != nil {
		return err
	}
	boxes := uncheckedBoxes(issue)
	if len(boxes) == 0 {
		return h.seatEndEscalate(beadID, actor, tip.Refusal)
	}
	return h.handBackRefusal(beadID, actor, tip.Refusal, boxes, r.Submission)
}

// handBackRefusal settles a refusal for the unticked boxes by the last hand-back
// the record holds for the bead and boxes. The first is handed back: its entry
// is written, then its escalation is filed and closed at once, then the bead is
// noted. A failed escalation takes the entry back, so nothing was handed back; a
// failed note keeps it, so the same submission files nothing again. A later
// submission's refusal opens an escalation a person answers, then is recorded. A
// submission already judged files nothing. handBackMu is held throughout, so one
// submission is never judged first by two passes. A later submission's escalation
// is logged once it is filed.
func (h *patrolScanHost) handBackRefusal(beadID, actor, refusal string, boxes []string, s *outbox.Submission) error {
	rec, err := h.openHandBack()
	if err != nil {
		return err
	}
	handBackMu.Lock()
	defer handBackMu.Unlock()
	kind, err := rec.classify(beadID, boxes, s.Head, s.SubmittedAt)
	if err != nil {
		return err
	}
	switch kind {
	case handBackSameSubmission:
		return nil
	case handBackLaterSubmission:
		if err := h.fileSeatEscalation(beadID, actor, refusal); err != nil {
			return err
		}
		h.d.logger.Printf("seat hand-back: %s: %d unchecked box(es) again, escalated and not handed back", beadID, len(boxes))
		return rec.record(beadID, boxes, s.Head, s.SubmittedAt)
	default:
		if err := rec.record(beadID, boxes, s.Head, s.SubmittedAt); err != nil {
			return err
		}
		if err := h.handBackEscalation(beadID, actor, refusal); err != nil {
			return errors.Join(err, rec.forget(beadID, boxes))
		}
		comment := func(id, text string) error {
			return h.recoveryBeads().AddCommentAs(id, patrolscan.Actor, text)
		}
		return handBackNotice(h.d.logger, comment, beadID, boxes)
	}
}

// openHandBack opens the hand-back record of the town: the seam's when set, else
// handBackRecordFor's.
func (h *patrolScanHost) openHandBack() (*handBackRecord, error) {
	if h.openHandBackRecord != nil {
		return h.openHandBackRecord(h.town())
	}
	return handBackRecordFor(h.town())
}

// handBackRecordFor opens the hand-back record of townRoot, creating its
// directory: a town that has handed no bead back has none yet.
func handBackRecordFor(townRoot string) (*handBackRecord, error) {
	path := filepath.Join(constants.TownRuntimePath(townRoot), "hand-back.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("creating the hand-back record's directory: %w", err)
	}
	return newHandBackRecord(path), nil
}

// uncheckedBoxes is the text of each box the bead still holds unticked, in order.
func uncheckedBoxes(issue *beads.Issue) []string {
	var boxes []string
	for _, item := range beads.AcceptanceItems(beads.AcceptanceText(issue)) {
		if item.Boxed && !item.Checked {
			boxes = append(boxes, item.Box)
		}
	}
	return boxes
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
	unticked := uncheckedBoxes(issue)
	if len(unticked) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "refused submission head %s\n%s\n", s.Head, uncheckedReadAndBuild)
	for _, box := range unticked {
		fmt.Fprintf(&b, "- [ ] %s\n  tick: %s\n", box, uncheckedTickCommand(beadID, box))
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
