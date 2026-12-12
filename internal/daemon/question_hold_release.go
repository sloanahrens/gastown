package daemon

import (
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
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
