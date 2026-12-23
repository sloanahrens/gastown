package daemon

import (
	"testing"
	"time"
)

// With each of overrun_guard, landing_infra and scheduled_maintenance off at
// start, startTickerGroup3 still makes its ticker, so a reload that switches the
// patrol on runs it from the next tick. landing_infra defaults on, so the config
// turns it off explicitly; the other two are opt-in and have no section. Each row
// reads only its own channel and waits on none of them.
func TestPatrolTickerGroup3(t *testing.T) {
	t.Parallel()
	off := false
	rows := []struct {
		patrol string
		pick   func(startTickerGroup3Chans) <-chan time.Time
	}{
		{"overrun_guard", func(c startTickerGroup3Chans) <-chan time.Time { return c.overrunGuard }},
		{"landing_infra", func(c startTickerGroup3Chans) <-chan time.Time { return c.landingInfra }},
		{"scheduled_maintenance", func(c startTickerGroup3Chans) <-chan time.Time { return c.scheduledMaintenance }},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{
				logger: discardLogger,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
					LandingInfra: &LandingInfraConfig{Enabled: &off},
				}},
			}
			chans, stop := d.startTickerGroup3(d.patrol())
			defer stop()
			if row.pick(chans) == nil {
				t.Fatalf("startTickerGroup3 made no %s ticker with the patrol off", row.patrol)
			}
		})
	}
}
