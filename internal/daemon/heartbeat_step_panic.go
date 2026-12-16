package daemon

import "fmt"

// noteHeartbeatStepPanic logs a panic recovered from one heartbeat step. The
// value is scrubbed and cut like a tier sweep cause, so it stays one line.
func (d *Daemon) noteHeartbeatStepPanic(name string, r any) {
	d.logger.Printf("Heartbeat step %q panicked; the step failed for this tick: %s", name, tierSweepScrubCause(fmt.Sprint(r)))
}
