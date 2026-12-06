package daemon

import (
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/patrolscan"
)

// seatStartingUp reports whether a dead-session seat is still starting up: its
// record says spawning or working and both times sit inside polecatSpawnGrace.
// "working" counts because the intent record reports a slung seat as working
// and dates the dispatch. A future-dated timestamp is not fresh.
func seatStartingUp(rec patrolscan.AgentRecord, workUpdated, now time.Time) bool {
	state := strings.TrimSpace(rec.State)
	if !strings.EqualFold(state, "spawning") && !strings.EqualFold(state, "working") {
		return false
	}
	recAge, workAge := now.Sub(rec.UpdatedAt), now.Sub(workUpdated)
	return !rec.UpdatedAt.IsZero() && !workUpdated.IsZero() &&
		recAge >= 0 && recAge < polecatSpawnGrace &&
		workAge >= 0 && workAge < polecatSpawnGrace
}
