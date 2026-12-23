package daemon

import (
	"testing"
	"time"
)

// With disk_maintenance, hm_sync and cloud_check off at start, startTickerGroup4
// still makes each ticker, so a reload that switches the patrol on runs it from
// the next tick. All three are opt-in and have no section here, so all are off.
// Each row reads only its own channel and waits on none of them.
func TestPatrolTickerGroup4(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		pick   func(startTickerGroup4Chans) <-chan time.Time
	}{
		{"disk_maintenance", func(c startTickerGroup4Chans) <-chan time.Time { return c.diskMaint }},
		{"hm_sync", func(c startTickerGroup4Chans) <-chan time.Time { return c.hmSync }},
		{"cloud_check", func(c startTickerGroup4Chans) <-chan time.Time { return c.cloudCheck }},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{
				logger:       discardLogger,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{}},
			}
			chans, stop := d.startTickerGroup4(d.patrol())
			defer stop()
			if row.pick(chans) == nil {
				t.Fatalf("startTickerGroup4 made no %s ticker with the patrol off", row.patrol)
			}
		})
	}
}
