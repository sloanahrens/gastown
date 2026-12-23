package daemon

import "time"

// newReconcilerTicker returns the reconciler patrol's tick channel, the interval
// the ticker was made with, and the func that stops it, ticking at the interval
// the patrol config in force names. The ticker comes from reconcilerTickerFn, so
// a test records the cadence without a real timer, and with no seam it is made
// through patrolTicker. Returning the interval lets a caller name the cadence it
// started without recomputing it (gt-1l4szw).
func (d *Daemon) newReconcilerTicker() (<-chan time.Time, time.Duration, func()) {
	interval := reconcilerInterval(d.patrol())
	newTicker := d.reconcilerTickerFn
	if newTicker == nil {
		ticks, stop := d.patrolTicker("reconciler", interval)
		return ticks, interval, stop
	}
	ticks, stop := newTicker(interval)
	return ticks, interval, stop
}

// startReconcilerTicker makes the reconciler patrol's tick channel and the func
// that stops it whether or not the patrol is on, so a reload that switches it on
// runs from the next tick; a tick while it is off does nothing, since runReconciler
// checks isPatrolActive (gt-9866my). When the patrol is on at start it logs the
// start line at the interval the ticker was made with, then runs one pass
// synchronously before returning, so a restarted daemon judges the town's duties
// at once instead of one interval later. The pass runs on the starting path on
// purpose, as the bird_reports and cloud_check patrols run once when their
// tickers start (gt-cqm51k), and only while the patrol is on (gt-ykyuuc).
func (d *Daemon) startReconcilerTicker() (<-chan time.Time, func()) {
	ticks, interval, stop := d.newReconcilerTicker()
	if !d.isPatrolActive("reconciler") {
		return ticks, stop
	}
	d.logger.Printf("Reconciler ticker started (interval %v)", interval)
	d.runReconciler()
	return ticks, stop
}
