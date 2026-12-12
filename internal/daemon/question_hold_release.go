package daemon

import (
	"context"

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
