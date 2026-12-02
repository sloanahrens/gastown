package daemon

import (
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

// idleUnderHoldLastLanding is the newest landing across rigs in the hour before
// now, or the zero time when none landed.
//
// It reads every record (Since with the zero time) and keeps the hour itself,
// because Since's hour window would drop a record with no landed_at silently:
// the zero time is older than any window, and a landing whose time is unknown
// is not a landing that did not happen. An unreadable landings file, a line the
// reader cannot parse, or a record with no landed_at fails the read naming its
// rig; a count short by a landing could hide the one that shows landings still
// run.
//
// The time is read as rec.LandedAt because land's landedAt accessor is
// unexported and this package cannot call it; land.Since reads the same field.
func idleUnderHoldLastLanding(townRoot string, rigs []string, now time.Time) (time.Time, error) {
	cutoff := now.Add(-60 * time.Minute)
	var newest time.Time
	for _, rig := range rigs {
		f, err := land.RigLandingsFile(townRoot, rig)
		if err != nil {
			return time.Time{}, fmt.Errorf("rig %q: %w", rig, err)
		}
		var unreadable string
		f.Logf = func(format string, args ...any) { unreadable = fmt.Sprintf(format, args...) }
		recs, err := f.Since(time.Time{})
		if err != nil {
			return time.Time{}, fmt.Errorf("rig %q: %w", rig, err)
		}
		if unreadable != "" {
			return time.Time{}, fmt.Errorf("rig %q: the landings file has lines this read could not parse", rig)
		}
		for _, rec := range recs {
			if rec.LandedAt.IsZero() {
				return time.Time{}, fmt.Errorf("rig %q: a landing record has no landed_at, so its time is unknown", rig)
			}
			if rec.LandedAt.Before(cutoff) {
				continue
			}
			if rec.LandedAt.After(newest) {
				newest = rec.LandedAt
			}
		}
	}
	return newest, nil
}
