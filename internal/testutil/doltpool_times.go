package testutil

import (
	"fmt"
	"time"
)

// doltPoolTimes is the pool's own timing record: build, lease-wait and reset
// totals, kept under the pool's mutex by the pool that counts them (gt-s2lpi9).
type doltPoolTimes struct {
	built, waited, reset time.Duration
	resets               int
}

// line states the times for releaseDoltPool's closing line, at 10ms resolution
// so sub-10ms timing noise cannot crowd out the seconds that matter.
func (t doltPoolTimes) line() string {
	const resolution = 10 * time.Millisecond
	return fmt.Sprintf("built %s, leases waited %s, %d resets took %s",
		t.built.Round(resolution), t.waited.Round(resolution), t.resets, t.reset.Round(resolution))
}
