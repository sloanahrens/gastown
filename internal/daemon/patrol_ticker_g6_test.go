package daemon

import (
	"strings"
	"testing"
	"testing/synctest"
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

// A reload that switches bird_reports on logs the next-tick line and the next
// tick runs the check; a reload back to off stops it, and a reload on again
// runs it again (gt-2yp01m). Each run logs one check line, which counts it.
func TestPatrolTickerReloadGroup6(t *testing.T) {
	t.Parallel()
	const onLine = "patrol bird_reports is switched on by this reload: its ticker exists, so it runs from the next tick"
	const checkLine = "daily reports are late or missing"
	t.Run("bird_reports", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			now := time.Date(2026, 11, 1, 9, 0, 0, 0, birdReportsTestZone)
			town := t.TempDir()
			birdReportsWriteDaily(t, town, "dunlin", now.Add(-27*time.Hour))
			d := birdReportsTestDaemon(town, now, nil)
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{BirdReports: &BirdReportsConfig{Enabled: on, Reporters: []string{"dunlin"}}}}
			}
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			pass := func() { d.runBirdReports(); synctest.Wait() } // one tick, joined
			// No clock advance: runBirdReports reads no last run or interval, so every tick is due.
			pass() // a tick while off: no check runs
			out := reload(cfg(true))
			if !strings.Contains(out, onLine) {
				t.Error("reload to on logged no bird_reports next-tick line")
			}
			if n := strings.Count(out, checkLine); n != 0 {
				t.Fatalf("a tick while off ran the check %d times before the reload to on", n)
			}
			pass() // the next tick after the reload to on
			if n := strings.Count(reload(cfg(false)), checkLine); n != 1 {
				t.Fatalf("a tick after the reload to on ran the check %d times, want once", n)
			}
			pass() // a tick after the reload to off
			if n := strings.Count(reload(cfg(true)), checkLine); n != 1 {
				t.Errorf("a tick after the reload to off ran the check: %d runs, want still 1", n)
			}
			pass() // the on-again control: one more tick reaches the check
			if n := strings.Count(reload(cfg(false)), checkLine); n != 2 {
				t.Errorf("a tick after the reload on again ran the check %d times, want 2", n)
			}
		})
	})
}
