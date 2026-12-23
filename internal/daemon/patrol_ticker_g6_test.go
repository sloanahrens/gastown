package daemon

import (
	"testing"
	"time"
)

// With bird_reports, patrol_scan and resource_sampler off at start,
// startTickerGroup6 still makes each ticker, so a reload that switches the
// patrol on runs it from the next tick. resource_sampler defaults on, so its
// config turns it off. Each row reads only its own channel and waits on none.
func TestPatrolTickerGroup6(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		pick   func(startTickerGroup6Chans) <-chan time.Time
	}{
		{"bird_reports", func(c startTickerGroup6Chans) <-chan time.Time { return c.birdReports }},
		{"patrol_scan", func(c startTickerGroup6Chans) <-chan time.Time { return c.patrolScan }},
		{"resource_sampler", func(c startTickerGroup6Chans) <-chan time.Time { return c.resourceSampler }},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{
				logger: discardLogger,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
					ResourceSampler: &PatrolConfig{Enabled: false},
				}},
			}
			if d.isPatrolActive(row.patrol) {
				t.Fatalf("%s is on in the config, so the row does not start it off", row.patrol)
			}
			chans, stop := d.startTickerGroup6(d.patrol())
			defer stop()
			if row.pick(chans) == nil {
				t.Fatalf("startTickerGroup6 made no %s ticker with the patrol off", row.patrol)
			}
		})
	}
}
