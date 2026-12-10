package scorecard

import (
	"fmt"
	"time"
)

// ReadDetailer describes what an Adapter's last read spent; an Adapter may
// implement it.
type ReadDetailer interface {
	ReadDetail() string
}

// ReadDetail reports how many clone syncs and git diffs the read made and how
// long they took, and how many landings its files cache answered.
func (a *conflictAdapter) ReadDetail() string {
	return fmt.Sprintf("sync %d in %s, diff %d in %s, cache hit %d",
		a.syncs, a.syncTook.Round(time.Millisecond),
		a.diffs, a.diffTook.Round(time.Millisecond),
		a.cacheHits)
}
