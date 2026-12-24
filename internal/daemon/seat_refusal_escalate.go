package daemon

import (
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
// escalated: the seat is resumed once (gt-txmk1c).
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
// the record holds for the bead and boxes. The first is handed back: its
// escalation is filed and closed at once and the bead is noted. A later
// submission's refusal opens an escalation a person answers. A submission already
// judged files nothing. The record is written last, so a failed step is returned
// and records nothing.
func (h *patrolScanHost) handBackRefusal(beadID, actor, refusal string, boxes []string, s *outbox.Submission) error {
	rec, err := handBackRecordFor(h.town())
	if err != nil {
		return err
	}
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
	case handBackFirst:
		if err := h.handBackEscalation(beadID, actor, refusal); err != nil {
			return err
		}
		comment := func(id, text string) error {
			return h.recoveryBeads().AddCommentAs(id, patrolscan.Actor, text)
		}
		if err := handBackNotice(h.d.logger, comment, beadID, boxes); err != nil {
			return err
		}
	}
	return rec.record(beadID, boxes, s.Head, s.SubmittedAt)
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
