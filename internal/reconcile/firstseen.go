package reconcile

import (
	"maps"
	"time"
)

// UpdateFirstSeen returns when each listed database was first seen. With no
// record (known false) every listed database gets the zero time, which reads
// as "has always existed", and prior is ignored. With a record, a listed
// database already in prior keeps its time, one without an entry gets now, and
// an entry not listed is kept so a database dropped from a listing for a moment
// does not restart its clock. prior is not modified.
func UpdateFirstSeen(prior map[string]time.Time, known bool, databases []string, now time.Time) map[string]time.Time {
	seen := make(map[string]time.Time, len(databases))
	if !known {
		for _, db := range databases {
			seen[db] = time.Time{}
		}
		return seen
	}
	maps.Copy(seen, prior)
	for _, db := range databases {
		if _, ok := seen[db]; !ok {
			seen[db] = now
		}
	}
	return seen
}
