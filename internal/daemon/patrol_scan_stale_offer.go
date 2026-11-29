package daemon

import (
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/polecat"
)

// staleHookOfferable reports whether an agent record's hook may be offered to
// the stale-hook clear. A record holding no hook has nothing to clear, and a
// seat inside its spawn grace is still mid-dispatch: gt sling writes the seat
// claim before it hooks the work bead, so between the two the work bead reads
// as handed back (gt-glpyp7).
//
// A spawning record with no update timestamp is refused as well. SpawnGrace
// reads a zero time as "grace over", but nothing dates the spawn and the sling
// may still be starting the seat, so the missing fact must not stand in for
// permission.
func staleHookOfferable(rec patrolscan.AgentRecord, now time.Time) bool {
	if strings.TrimSpace(rec.HookBead) == "" {
		return false
	}
	if rec.UpdatedAt.IsZero() && beads.AgentState(strings.TrimSpace(rec.State)).IsSpawning() {
		return false
	}
	return !polecat.SpawnGrace(rec.State, rec.UpdatedAt, now, polecatSpawnGrace)
}
