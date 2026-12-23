package daemon

// recoverPatrolPanic is deferred in a patrol's own goroutine (gt-5s29no), so a
// panic in the pass is logged and recorded for the heartbeat-step-panic
// attention item instead of ending the daemon. It is the deferred function
// itself, because recover works only when a deferred function calls it.
func (d *Daemon) recoverPatrolPanic(name string) {
	if r := recover(); r != nil {
		d.noteHeartbeatStepPanic("patrol:"+name, r)
	}
}
