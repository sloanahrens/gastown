package cmd

import (
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/intent"
)

// ingestPriorTurn brings the seat's intent record up to the TURN END note it
// left on the bead it was slung on, so a re-sling keeps the prior turn's
// facts. It never stops the sling: a failed read or write only warns with the
// seat and the error.
func ingestPriorTurn(townRoot string, seat intent.Seat, show func(id string) (*beads.Issue, error), now time.Time, warn func(format string, args ...any)) {
	if err := daemon.IngestPriorTurnEnd(townRoot, seat.Rig, seat.Name, show, now); err != nil {
		warn("sling: ingesting the prior turn end of seat %s: %v", seat, err)
	}
}
