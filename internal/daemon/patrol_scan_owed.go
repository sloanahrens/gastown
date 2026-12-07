package daemon

import "sync/atomic"

// sweepOrOwe runs a between-pass sweep under the patrol_scan flag. A held flag
// sets owed and logs the deferral, so runOwedSweep runs it on release (gt-fcc1d9).
// owed is cleared before run starts, so a sweep owed during run is kept.
func sweepOrOwe(flag, owed *atomic.Bool, run func(), logf func(string, ...any)) {
	if runUnderPatrolScanFlag(flag, func() {
		owed.Store(false)
		run()
	}) {
		return
	}
	owed.Store(true)
	logf("patrol_scan: between-pass sweep deferred, the patrol_scan flag is held")
}

// runOwedSweep calls sweep once when owed is set, clearing it first; otherwise
// it does nothing (gt-fcc1d9).
func runOwedSweep(owed *atomic.Bool, sweep func()) {
	if owed.CompareAndSwap(true, false) {
		sweep()
	}
}
