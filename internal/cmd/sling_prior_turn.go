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

// markSlungKeepingPriorTurn ingests the prior turn end, then records the sling
// with MarkSlung. MarkSlung clears the slung bead the ingest finds that note
// through, so this order keeps LastWorkBead naming the bead the seat last
// finished (gt-5rqwba). In startSession the bead read is one Show through the
// sling's own store, bounded by bd's subprocess timeout; a failed ingest and a
// failed MarkSlung each only warn.
func markSlungKeepingPriorTurn(townRoot string, seat intent.Seat, agent string, show func(id string) (*beads.Issue, error), now time.Time, warn func(format string, args ...any)) {
	ingestPriorTurn(townRoot, seat, show, now, warn)
	if err := intent.MarkSlung(townRoot, seat, agent, "gt sling", now); err != nil {
		warn("sling: recording the agent for seat %s: %v", seat, err)
	}
}
