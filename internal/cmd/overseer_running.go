package cmd

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/schedulerrun"
)

// overseerRunningSeats reports how many polecat seats are working. It reads
// without sweeping stale reservations, so a heartbeat check does not change the
// town, and it returns a snapshot error rather than a zero: a caller must not
// read an unreadable town as an idle one (gt-1l9x7e).
func overseerRunningSeats(townRoot string, snapshot func(townRoot string, clean bool) (schedulerrun.Seats, error)) (int, error) {
	seats, err := snapshot(townRoot, false)
	if err != nil {
		return 0, fmt.Errorf("reading running seats: %w", err)
	}
	return seats.Working, nil
}
