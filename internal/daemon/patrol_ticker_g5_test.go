package daemon

import (
	"testing"
	"time"
)

// With scheduled_slings, spec_dispatch and overseer_report off at start,
// startTickerGroup5 still makes each ticker, so a reload that switches the
// patrol on runs it from the next tick. Each row reads only its own channel.
func TestPatrolTickerGroup5(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		pick   func(startTickerGroup5Chans) <-chan time.Time
	}{
		{"scheduled_slings", func(c startTickerGroup5Chans) <-chan time.Time { return c.scheduledSlings }},
		{"spec_dispatch", func(c startTickerGroup5Chans) <-chan time.Time { return c.specDispatch }},
		{"overseer_report", func(c startTickerGroup5Chans) <-chan time.Time { return c.overseerReport }},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			// spec_dispatch defaults on, so every row turns it off.
			off := false
			d := &Daemon{
				logger:       discardLogger,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{SpecDispatch: &SpecDispatchConfig{Enabled: &off}}},
			}
			chans, stop := d.startTickerGroup5(d.patrol())
			defer stop()
			if row.pick(chans) == nil {
				t.Fatalf("startTickerGroup5 made no %s ticker with the patrol off", row.patrol)
			}
		})
	}
}
