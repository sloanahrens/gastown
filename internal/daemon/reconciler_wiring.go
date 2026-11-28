package daemon

import "time"

// newReconcilerTicker returns the reconciler patrol's tick channel, the interval
// the ticker was made with, and the func that stops it, ticking at the interval
// the patrol config in force names. The ticker comes from reconcilerTickerFn, so
// a test records the cadence without a real timer. Returning the interval lets a
// caller name the cadence it started without recomputing it (gt-1l4szw).
func (d *Daemon) newReconcilerTicker() (<-chan time.Time, time.Duration, func()) {
	interval := reconcilerInterval(d.patrol())
	newTicker := d.reconcilerTickerFn
	if newTicker == nil {
		newTicker = func(interval time.Duration) (<-chan time.Time, func()) {
			ticker := time.NewTicker(interval)
			return ticker.C, ticker.Stop
		}
	}
	ticks, stop := newTicker(interval)
	return ticks, interval, stop
}

// startReconcilerTicker returns the reconciler patrol's tick channel and the
// func that stops it, or two nils when the patrol is off, so a town that does
// not run the patrol starts no ticker at all (gt-ykyuuc). When it starts a
// ticker it logs the start line at the interval the ticker was made with, then
// runs one pass synchronously before returning, so a restarted daemon judges
// the town's duties at once instead of one interval later. The pass runs on the
// starting path on purpose, as the bird_reports and cloud_check patrols run
// once when their tickers start (gt-cqm51k).
func (d *Daemon) startReconcilerTicker() (<-chan time.Time, func()) {
	if !d.isPatrolActive("reconciler") {
		return nil, nil
	}
	ticks, interval, stop := d.newReconcilerTicker()
	d.logger.Printf("Reconciler ticker started (interval %v)", interval)
	d.runReconciler()
	return ticks, stop
}
