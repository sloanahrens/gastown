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

// guardIteration runs one iteration of a patrol loop and reports whether it
// panicked, so the loop goes on (gt-u3le78). It records as recoverPatrolPanic does.
func (d *Daemon) guardIteration(name string, run func()) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			d.noteHeartbeatStepPanic("patrol:"+name, r)
			panicked = true
		}
	}()
	run()
	return false
}
