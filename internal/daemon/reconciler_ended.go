package daemon

// reconcilerCycleEnded takes the duties a reconciler-started cycle held, so a
// later cycle does not park a stale list, and parks them at the failure time
// for the cycle's reason when it failed (gt-1d9l9g).
func (d *Daemon) reconcilerCycleEnded(res maintenanceGCResult) {
	held := d.takeHeldDuties()
	if res.outcome == gcOutcomeFailed && len(held) > 0 {
		d.parkOrRemember(held, d.maintenance().now(), res.reason)
	}
}
