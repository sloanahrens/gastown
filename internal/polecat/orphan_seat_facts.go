package polecat

import (
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// orphanSeatFactsBlocker answers whether a seat's intent-record facts forbid
// removing its partial orphan directory. Only a failed spawn leaves one, so
// any finished-turn fact is evidence of work the directory cannot prove gone:
// the caller refuses, and the blocker names the first set fact in list order,
// so the same seat always refuses with the same reason.
//
// answered false means the record says nothing about the seat's work and the
// caller reads the agent bead as before. A read error answers nothing and is
// returned, so an unreadable record is refused, never read as a free seat.
// Wiring it into removePartialOrphanPolecatDir is gt-hbrg6i's task (2.3c2a-ii).
func orphanSeatFactsBlocker(f seatfacts.Facts, readErr error) (blocker string, answered bool, err error) {
	if readErr != nil {
		return "", false, readErr
	}
	facts := []struct{ field, value string }{
		{"turn_state", f.TurnState},
		{"exit_type", f.ExitType},
		{"cleanup_status", f.CleanupStatus},
		{"work_bead", f.WorkBead},
		{"last_work_bead", f.LastWorkBead},
	}
	for _, fact := range facts {
		if fact.value != "" {
			return fact.field + "=" + fact.value, true, nil
		}
	}
	return "", false, nil
}
