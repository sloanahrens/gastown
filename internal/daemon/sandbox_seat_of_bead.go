package daemon

import (
	"slices"

	"github.com/steveyegge/gastown/internal/polecat"
)

// sandboxSeatsOfBead names the polecats whose sandbox record says they were
// slung beadID in rig (gt-vmaxkv). An empty beadID names none, an unreadable
// record is skipped, and an unlistable registry is the error, with no names.
func sandboxSeatsOfBead(townRoot, rig, beadID string) ([]string, error) {
	if beadID == "" {
		return nil, nil
	}
	seats, err := outboxPollSeats(townRoot)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, seat := range seats {
		if seat.err == nil && seat.rec.Rig == rig && seat.rec.WorkBead == beadID &&
			polecat.CheckSandboxSeatNames(rig, seat.rec.Polecat) == nil {
			names = append(names, seat.rec.Polecat)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}
