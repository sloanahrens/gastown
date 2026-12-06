package polecat

import (
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
)

// SubmissionLanded reports whether the submission a seat's intent record holds
// is recorded as landed in its rig's landing log (gt-jhz3t0). It is the one
// definition the pool's occupancy, the patrol's seat cap and the polecat
// classifier all read, so they cannot disagree about a landed seat.
//
// A submitted seat is landed only when a landing record for its work bead exists
// and was written at or after the submission the record holds. A landing that
// failed or was rejected writes no record, so it does not release the seat; a
// record older than the submission belongs to an earlier turn of the bead, so
// it does not release the resubmitted seat either. A submission with no
// SubmittedAt has nothing to outlive, so any record for its bead counts.
//
// A files-mode seat submits nothing through its record: its landed turn is
// recorded as turn_state done on the bead it was slung (gt-b00f7h). Such a seat
// is landed when a landing record for its slung bead was written at or after the
// sling, so a landing of an earlier turn does not free it. A zero SlungAt names
// no turn, so the seat is not landed.
//
// A read failure is returned rather than read as "not landed" here: each
// caller decides what an unreadable landing log means for its count.
func SubmissionLanded(townRoot, rig string, rec intent.Record) (bool, error) {
	if rec.Submitted() {
		if rec.WorkBead == "" {
			return false, nil
		}
		return landedSince(townRoot, rig, rec.WorkBead, rec.SubmittedAt)
	}
	if rec.TurnState == string(beads.AgentStateDone) && rec.SlungBead != "" && !rec.SlungAt.IsZero() {
		return landedSince(townRoot, rig, rec.SlungBead, rec.SlungAt)
	}
	return false, nil
}

// landedSince reports whether the rig's landing log holds a record for bead
// written at or after since. A zero since has no time to be before, so any
// record for bead counts.
func landedSince(townRoot, rig, bead string, since time.Time) (bool, error) {
	landings, err := land.RigLandingsFile(townRoot, rig)
	if err != nil {
		return false, err
	}
	latest, found, err := landings.LatestForBead(bead)
	if err != nil {
		return false, fmt.Errorf("reading the landing record of %s: %w", bead, err)
	}
	if !found {
		return false, nil
	}
	if since.IsZero() {
		return true, nil
	}
	return !latest.LandedAt.Before(since), nil
}
