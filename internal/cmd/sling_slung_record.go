package cmd

import (
	"time"

	"github.com/steveyegge/gastown/internal/intent"
)

// recordSlungBead records the bead a sling starts the seat's session on. It
// never stops the sling: an empty bead is left alone, a failed write only warns.
func recordSlungBead(townRoot string, seat intent.Seat, bead string, now time.Time, warn func(format string, args ...any)) {
	if bead == "" {
		return
	}
	if err := intent.RecordSlungBead(townRoot, seat, bead, "gt sling", now); err != nil {
		warn("sling: recording the slung bead %s on seat %s: %v", bead, seat, err)
	}
}
