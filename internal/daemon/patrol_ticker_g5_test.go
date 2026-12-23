package daemon

import (
	"testing"
	"time"
)

// With scheduled_slings and overseer_report off at start, startTickerGroup5
// still makes each ticker, so a reload that switches the patrol on runs it from
// the next tick. Each row reads only its own channel and waits on none of them.
func TestPatrolTickerGroup5(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		pick   func(startTickerGroup5Chans) <-chan time.Time
	}{
		{"scheduled_slings", func(c startTickerGroup5Chans) <-chan time.Time { return c.scheduledSlings }},
		{"overseer_report", func(c startTickerGroup5Chans) <-chan time.Time { return c.overseerReport }},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{
				logger:       discardLogger,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{}},
			}
			chans, stop := d.startTickerGroup5(d.patrol())
			defer stop()
			if row.pick(chans) == nil {
				t.Fatalf("startTickerGroup5 made no %s ticker with the patrol off", row.patrol)
			}
		})
	}
}
