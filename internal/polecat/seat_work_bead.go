package polecat

import (
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// seatWorkBead answers the bead a seat's hook is on: the intent record's
// work_bead. A record that could not be read is an error with no bead id,
// never the agent bead's hook: a failed read leaves the bead unverified, and
// answering the bead there would read work the record's failure cannot clear
// (gt-5f7sqt). The fallback for a record with no work_bead, the agent-bead
// fields it reads, and every caller come with gt-a12vg7.
func seatWorkBead(facts seatfacts.Facts, readErr error, _ *beads.AgentFields) (string, error) {
	if readErr != nil {
		return "", readErr
	}
	return facts.WorkBead, nil
}
