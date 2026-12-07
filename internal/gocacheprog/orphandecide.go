package gocacheprog

import "time"

// decideOrphans chooses which orphan bodies may be deleted now. An orphan with no
// recorded first-seen time is recorded at now and kept, so it is never deleted on its
// first sighting. A recorded orphan is deleted when protectFrom is zero (no journal is
// live) or it was first seen before protectFrom, the earliest start of a live journal:
// a process that started before the body was orphaned may still hold its path. A
// recorded id that is no longer an orphan is forgotten. It returns the ids to delete,
// in the order of orphans, and the first-seen map to keep; firstSeen is not modified.
func decideOrphans(orphans []string, firstSeen map[string]time.Time, protectFrom, now time.Time) (del []string, keep map[string]time.Time) {
	keep = map[string]time.Time{}
	for _, id := range orphans {
		at, seen := firstSeen[id]
		switch {
		case !seen:
			keep[id] = now
		case protectFrom.IsZero() || at.Before(protectFrom):
			del = append(del, id)
		default:
			keep[id] = at
		}
	}
	return del, keep
}
