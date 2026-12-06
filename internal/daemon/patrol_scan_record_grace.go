package daemon

import "time"

// recordUnderGrace reports whether the record walk must still skip a record as
// too young to judge. The grace keeps a sandbox still coming up from being
// judged, and a seat the walk has already sampled dead is not coming up, so any
// dead sample lifts it (gt-svowzx).
func recordUnderGrace(now, created time.Time, deadSamples int) bool {
	return !created.IsZero() && deadSamples == 0 && now.Sub(created) < sandboxRecordGrace
}
