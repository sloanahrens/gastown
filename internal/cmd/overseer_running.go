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

// overseerSeats reports the seat picture the overseer beat reads. It scans
// every seat with polecatSeatSnapshotForTown, because the admission snapshot
// behind schedulerSeats reports Working 0 at scheduler.max_polecats -1 or 0
// (gt-k7qlpp). A scan error is returned as it comes.
func overseerSeats(townRoot string, _ bool) (schedulerrun.Seats, error) {
	snapshot, err := polecatSeatSnapshotForTown(slingStores{}, townRoot, townRegistry(), nil)
	if err != nil {
		return schedulerrun.Seats{}, err
	}
	return overseerSeatsFromSnapshot(snapshot), nil
}

// overseerSeatsFromSnapshot maps a seat snapshot to the picture the beat reads.
// A seat inside its spawn grace is a seat the sling just started, before its
// session is listed, so the beat reads it as running and adds it to Working.
func overseerSeatsFromSnapshot(snapshot polecatCapacitySnapshot) schedulerrun.Seats {
	return schedulerrun.Seats{
		Max:             snapshot.Max,
		Working:         snapshot.Working + snapshot.Spawning,
		RecoveryBlocked: snapshot.RecoveryBlocked,
		ReusableIdle:    snapshot.ReusableIdle,
		Parked:          snapshot.Parked,
		PendingMR:       snapshot.PendingMR,
	}
}
