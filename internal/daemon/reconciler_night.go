package daemon

import (
	"strings"

	"github.com/steveyegge/gastown/internal/config"
)

// reconcilerNightDuties answers which of duties a maintenance cycle can still
// fix once tonight's backup night is on disk: backup and the gc of a database
// the night does not hold cannot be fixed, since the cycle copies nothing and
// skips that gc, so they go to left; the rest stay in keep. Both keep input
// order, and an untaken night keeps every duty and leaves none (gt-ab8okf).
func reconcilerNightDuties(duties, held []string, taken bool) (keep, left []string) {
	if !taken {
		return duties, nil
	}
	holds := make(map[string]bool, len(held))
	for _, db := range held {
		holds[db] = true
	}
	for _, duty := range duties {
		db, isGC := strings.CutPrefix(duty, config.ReconcilerDutyGC+":")
		if duty == config.ReconcilerDutyBackup || (isGC && !holds[db]) {
			left = append(left, duty)
			continue
		}
		keep = append(keep, duty)
	}
	return keep, left
}
