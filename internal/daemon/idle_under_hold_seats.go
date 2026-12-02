package daemon

import (
	"errors"

	"github.com/steveyegge/gastown/internal/townhealth"
)

// idleUnderHoldFreeSeats reports whether the newest dispatcher tick saw a seat
// with room under its cap. ticks are the recorded ticks, oldest first, so only
// the last one counts. No tick, or a newest tick whose roster could not be
// read, is an error and never false: an unreadable roster could hide a free
// seat (gt-xiw7o). A tick with no seats is false, because the pool is closed.
func idleUnderHoldFreeSeats(ticks []townhealth.DispatchTick) (bool, error) {
	if len(ticks) == 0 {
		return false, errors.New("no dispatcher tick recorded yet")
	}
	newest := ticks[len(ticks)-1]
	if newest.RosterUnreadable {
		return false, errors.New("the newest dispatcher tick could not read its roster")
	}
	for _, s := range newest.Seats {
		if s.Live < s.Cap {
			return true, nil
		}
	}
	return false, nil
}
