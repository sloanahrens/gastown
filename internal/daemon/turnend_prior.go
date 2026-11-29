package daemon

import (
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
)

// IngestPriorTurnEnd brings polecat name's intent record in rig up to the TURN
// END note the seat left on the bead it was slung on, read through show and
// dated by now, so a prior turn's facts survive a re-sling. The error is
// returned unchanged so the caller decides whether a failed read stops it.
func IngestPriorTurnEnd(townRoot, rig, name string, show func(id string) (*beads.Issue, error), now time.Time) error {
	seat := intent.Seat{Rig: rig, Role: constants.RolePolecat, Name: name}
	return ingestTurnEnd(townRoot, seat, rig+"/polecats/"+name, show, now)
}
