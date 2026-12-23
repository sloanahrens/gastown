package daemon

import "time"

// patrolTicker always makes the ticker, so the channel is never nil and a reload
// that switches the patrol on is picked up. The tick checks isPatrolActive; a
// changed interval still takes effect at the next daemon start.
func (d *Daemon) patrolTicker(name string, interval time.Duration) (<-chan time.Time, func()) {
	ticker := time.NewTicker(interval)
	d.logger.Printf("%s ticker started (interval %v, patrol active %v)", name, interval, d.isPatrolActive(name))
	return ticker.C, ticker.Stop
}
