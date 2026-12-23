package daemon

import (
	"maps"
	"time"
)

// patrolTicker always makes the ticker, so the channel is never nil and a reload
// that switches the patrol on is picked up. The tick checks isPatrolActive. A
// changed interval still takes effect at the next daemon start.
func (d *Daemon) patrolTicker(name string, interval time.Duration) (<-chan time.Time, func()) {
	d.tickerCadenceMu.Lock()
	if d.tickerCadence == nil {
		d.tickerCadence = map[string]time.Duration{}
	}
	d.tickerCadence[name] = interval
	d.tickerCadenceMu.Unlock()

	ticker := time.NewTicker(interval)
	d.logger.Printf("%s ticker started (interval %v, patrol active %v)", name, interval, d.isPatrolActive(name))
	return ticker.C, ticker.Stop
}

// runningTickerCadences returns a copy of the cadence each patrol ticker was built with.
func (d *Daemon) runningTickerCadences() map[string]time.Duration {
	d.tickerCadenceMu.Lock()
	defer d.tickerCadenceMu.Unlock()
	return maps.Clone(d.tickerCadence)
}
