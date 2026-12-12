package daemon

import (
	"context"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/question"
)

// questionHeldBeads returns the ids of the open question-held beads in every
// known rig, in rig order. A rig whose read fails is logged and skipped.
func (d *Daemon) questionHeldBeads() []string {
	var ids []string
	for _, rig := range d.getKnownRigs() {
		issues, err := d.workBeads(d.workBeadsEnv(rig), workBeadReadTimeout).
			List(beads.ListOptions{Label: constants.LabelQuestionHeld, Status: "open"})
		if err != nil {
			d.logger.Printf("question_hold_release: skipping rig %s: %v", rig, err)
			continue
		}
		for _, is := range issues {
			ids = append(ids, is.ID)
		}
	}
	return ids
}

// releaseQuestionHolds removes the question-held label from every bead no open
// question lists, through the bead's own database: the route gt ask wrote the
// label through. The daemon writes a label here, which no collector in
// attention_questions.go does. A removal that fails is logged with its id and
// the remaining beads are still released. A pass that released at least one
// bead logs how many and which; one that released none logs no such line.
func (d *Daemon) releaseQuestionHolds() {
	release := d.releaseQuestionHold
	if release == nil {
		release = func(id string) error {
			db := beads.New(beads.ResolveBeadsDirForID(beads.ResolveBeadsDir(d.config.TownRoot), id))
			return db.Update(id, beads.UpdateOptions{RemoveLabels: []string{constants.LabelQuestionHeld}})
		}
	}
	var released []string
	for _, id := range d.questionHoldsToRelease() {
		if err := release(id); err != nil {
			d.logger.Printf("question_hold_release: cannot release %s: %v", id, err)
			continue
		}
		released = append(released, id)
	}
	if len(released) > 0 {
		d.logger.Printf("question_hold_release: released %d: %s", len(released), strings.Join(released, ", "))
	}
}

// questionHoldsToRelease returns the ids of the question-held beads that no
// open question still lists under its ## Held work section. The open questions
// are read before any rig, and a failed read returns nil having read no rig:
// a question left out would release a bead it still holds. It only reads.
func (d *Daemon) questionHoldsToRelease() []string {
	issues, err := d.productionQuestionReads().list(context.Background())
	if err != nil {
		d.logger.Printf("question_hold_release: cannot read the open questions, releasing nothing: %v", err)
		return nil
	}
	var descriptions []string
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		descriptions = append(descriptions, issue.Description)
	}
	return question.ReleasableHolds(d.questionHeldBeads(), descriptions)
}
