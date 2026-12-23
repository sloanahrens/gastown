package daemon

import (
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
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

	t.Run("patrol_scan", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			town := t.TempDir()
			registerTestRigs(t, town, map[string]string{"alpha": "al"})
			// alpha's polecats path is a file, so the cut sweep logs a listing error.
			mustMkdirAll(t, filepath.Join(town, "alpha"))
			writeFile(t, filepath.Join(town, "alpha", "polecats"), "")
			// The last run is now, so no tick is due and each tick runs only the cut sweep:
			// with the patrol off, "no line" comes from the patrol being off, not from a skipped sweep.
			savePatrolLastRunForTest(t, town, time.Now())
			d := &Daemon{config: &Config{TownRoot: town}, logger: discardLogger}
			d.rigBeadShowFn = func(_, id string) (*beads.Issue, error) { return &beads.Issue{ID: id}, nil }
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{PatrolScan: &PatrolScanConfig{Enabled: on}}}
			}
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			const cutLine = "patrol_scan: alpha: error: listing polecats:"
			pass := func() { d.triggerPatrolScanCheckDue(); synctest.Wait() } // one tick, joined
			pass()                                                            // a tick while off: no cut sweep runs
			out := reload(cfg(true))
			if !strings.Contains(out, "patrol patrol_scan is switched on by this reload: its ticker exists, so it runs from the next tick") {
				t.Error("reload to on logged no patrol_scan next-tick line")
			}
			if n := strings.Count(out, cutLine); n != 0 {
				t.Fatalf("a tick while off ran the cut sweep %d times before the reload to on; log:\n%s", n, out)
			}
			pass() // the next tick after the reload to on
			out = reload(cfg(false))
			if n := strings.Count(out, cutLine); n != 1 {
				t.Fatalf("a tick after the reload to on ran the cut sweep %d times, want once; log:\n%s", n, out)
			}
			pass() // a tick after the reload to off
			out = reload(cfg(true))
			if n := strings.Count(out, cutLine); n != 1 {
				t.Errorf("a tick after the reload to off ran the cut sweep: %d runs, want still 1; log:\n%s", n, out)
			}
			pass() // the on-again control: one more tick runs the sweep
			out = reload(cfg(false))
			if n := strings.Count(out, cutLine); n != 2 {
				t.Errorf("a tick after the reload on again ran the cut sweep %d times, want 2; log:\n%s", n, out)
			}
		})
	})

	t.Run("resource_sampler", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{ResourceSampler: &PatrolConfig{Enabled: on}}}
			}
			// A nil clock makes d.clk() the bubble clock, which the sampler's due check reads with its in-memory last sample.
			d, fake, _ := newSamplerDaemon(t, t.TempDir(), nil, cfg(false))
			d.diskMaint.dispatch = func(func()) {} // no runner tick starts
			reload := group3Reload(t, d)
			pass := func() { d.triggerResourceSampler(); synctest.Wait() } // one tick, joined
			// A fresh sampler has no last sample, so the tick while off is due: no sample is read, and that is the patrol being off.
			pass()
			out := reload(cfg(true))
			if !strings.Contains(out, "patrol resource_sampler is switched on by this reload: its ticker exists, so it runs from the next tick") {
				t.Error("reload to on logged no resource_sampler next-tick line")
			}
			if fake.ticks != 0 {
				t.Fatalf("a tick while off sampled %d times before the reload to on", fake.ticks)
			}
			pass() // the next tick after the reload to on
			if fake.ticks != 1 {
				t.Fatalf("a tick after the reload to on sampled %d times, want once", fake.ticks)
			}
			reload(cfg(false))
			// The due check reads the bubble clock and the last sample, so advance past the interval: a tick still on would sample.
			time.Sleep(resourceSamplerInterval(d.patrol()) + time.Second) //testpolicy:allow no-sleep — inside the synctest bubble this advances the fake clock
			pass()                                                        // a tick after the reload to off
			if fake.ticks != 1 {
				t.Errorf("a tick after the reload to off sampled: %d samples, want still 1", fake.ticks)
			}
			reload(cfg(true))
			pass() // the on-again control: one more tick samples
			if fake.ticks != 2 {
				t.Errorf("a tick after the reload on again sampled %d times, want 2", fake.ticks)
			}
		})
	})

	// A due tick calls the gate seam for the town's timer check, then for its gh
	// check: no gh record exists, so that check is due on its first run too, and
	// the seam's answer records the hour (ghGateInterval). So the first on-tick
	// calls the seam twice. The on-again tick is due by the clock, but its gh check
	// waits out that hour, so it calls the seam once.
	t.Run("patrol_scan_due", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: discardLogger}
			// No rig is registered and no last run is recorded, so every tick is due.
			calls := 0
			d.patrolScanGateRunner = func(string, string) (string, error) {
				calls++
				return "", nil
			}
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{PatrolScan: &PatrolScanConfig{Enabled: on}}}
			}
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			pass := func() { d.triggerPatrolScanIfDue(); synctest.Wait() } // one tick, joined
			pass()                                                         // a due tick while off: the seam is not called
			if calls != 0 {
				t.Fatalf("a due tick while off called the gate seam %d times, want 0", calls)
			}
			reload(cfg(true))
			pass() // a due tick while on: the timer check, then the first gh check
			if calls != 2 {
				t.Fatalf("a due tick after the reload to on called the gate seam %d times, want 2", calls)
			}
			reload(cfg(false))
			time.Sleep(patrolScanInterval(cfg(true)) + time.Second) //testpolicy:allow no-sleep — inside the synctest bubble this advances the fake clock
			pass()                                                  // due by the clock, but off: the seam is not called
			if calls != 2 {
				t.Errorf("a due tick while off, past the interval, called the gate seam: %d calls, want still 2", calls)
			}
			reload(cfg(true))
			pass() // on again: the timer check runs; the gh check waits out its hour
			if calls != 3 {
				t.Errorf("a due tick after the reload on again called the gate seam %d times, want 3", calls)
			}
		})
	})
}
