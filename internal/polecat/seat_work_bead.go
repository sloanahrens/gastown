package polecat

import (
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// seatWorkBead answers the bead a seat's hook is on from its intent record
// alone: the work bead of a recorded turn, the slung bead of a seat still
// working, and "" for a silent record. The agent bead is not consulted, so a
// hook it holds that the record does not name is no answer (gt-vlzitq).
//
// A record that cannot be read is returned as its error with no bead id, never
// answered from a bead: a failed read leaves the hook unverified, and answering
// it there would read work the failure cannot clear (gt-5f7sqt).
func seatWorkBead(facts seatfacts.Facts, readErr error) (string, error) {
	if readErr != nil {
		return "", readErr
	}
	_, workBead, _ := seatfacts.State(facts)
	return workBead, nil
}
