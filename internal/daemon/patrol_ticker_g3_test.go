package daemon

import (
	"cmp"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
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

// group3Reload runs a reload the way TestPatrolTickerReloadFindingsFiler does and returns the log so far.
func group3Reload(t *testing.T, d *Daemon) func(*DaemonPatrolConfig) string {
	logs := &lockedBuffer{}
	d.logger = log.New(logs, "", 0)
	var next *DaemonPatrolConfig
	d.seams.readPatrolConfig = func(string) (*DaemonPatrolConfig, error) { return next, nil }
	settings := filepath.Join(d.config.TownRoot, "settings", "config.json")
	return func(cfg *DaemonPatrolConfig) string {
		next = cfg
		writeReloadSettings(t, settings, cfg)
		patrolConfigStep(t)(d)
		return logs.String()
	}
}

func writeReloadSettings(t *testing.T, path string, cfg *DaemonPatrolConfig) {
	doc := DaemonPatrolConfig{}
	if cfg != nil {
		doc = *cfg
	}
	doc.Type = cmp.Or(doc.Type, "daemon-patrol-config")
	doc.Version = cmp.Or(doc.Version, 1)
	writeJSONFile(t, path, map[string]any{"type": "town-settings", "version": 1, "daemon": doc})
}

// group3Reload's file is one the town's settings readers accept (gt-fhucey).
func TestGroup3ReloadWritesATownSettingsDocument(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	d := &Daemon{config: &Config{TownRoot: townRoot}}
	reload := group3Reload(t, d)
	reload(&DaemonPatrolConfig{Patrols: &PatrolsConfig{OverrunGuard: &OverrunGuardConfig{Enabled: true}}})

	if _, err := agentconfig.LoadOrCreateTownSettings(agentconfig.TownSettingsPath(townRoot)); err != nil {
		t.Fatalf("LoadOrCreateTownSettings refused the file: %v", err)
	}
	cfg, err := ReadPatrolConfig(townRoot)
	if err != nil {
		t.Fatalf("ReadPatrolConfig refused the file: %v", err)
	}
	if cfg == nil || !IsPatrolEnabled(cfg, "overrun_guard") {
		t.Errorf("ReadPatrolConfig = %+v, want overrun_guard enabled", cfg)
	}
	t.Run("nil config", func(t *testing.T) {
		t.Parallel()
		writeReloadSettings(t, agentconfig.TownSettingsPath(townRoot), nil)
		if _, err := agentconfig.LoadOrCreateTownSettings(agentconfig.TownSettingsPath(townRoot)); err != nil {
			t.Fatalf("LoadOrCreateTownSettings refused the nil-config file: %v", err)
		}
		if _, err := ReadPatrolConfig(townRoot); err != nil {
			t.Fatalf("ReadPatrolConfig refused the nil-config file: %v", err)
		}
	})
}

// Each row starts with its patrol off. A reload to on logs the next-tick line, the next tick reaches the patrol once, and a reload back to off leaves the next tick with no effect (gt-6pctls).
func TestPatrolTickerReloadGroup3(t *testing.T) {
	t.Parallel()
	const onLine = " is switched on by this reload: its ticker exists, so it runs from the next tick"

	t.Run("overrun_guard", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := passDaemon(t)
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverrunGuard: &OverrunGuardConfig{Enabled: on}}}
			}
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			if !strings.Contains(reload(cfg(true)), "patrol overrun_guard"+onLine) {
				t.Error("reload to on logged no overrun_guard line")
			}
			d.triggerOverrunGuard()
			synctest.Wait()
			ranAt := d.overrunGuardRun.last()
			if ranAt.IsZero() {
				t.Fatal("a tick after the reload to on ran no overrun_guard pass")
			}
			reload(cfg(false))
			// The due check reads the bubble clock, so advance it past the interval: a tick still finding the patrol on would run a pass.
			time.Sleep(overrunGuardInterval(d.patrol()) + time.Second) //testpolicy:allow no-sleep — inside the synctest bubble this advances the fake clock
			d.triggerOverrunGuard()
			synctest.Wait()
			if got := d.overrunGuardRun.last(); !got.Equal(ranAt) {
				t.Errorf("a tick after the reload to off ran a pass: last run %v, want still %v", got, ranAt)
			}
			// The clock was already advanced past the interval, so this tick is due: a pass here shows the off tick was a real off check.
			reload(cfg(true))
			d.triggerOverrunGuard()
			synctest.Wait()
			if got := d.overrunGuardRun.last(); !got.After(ranAt) {
				t.Errorf("a tick after the reload back to on must run a pass (last run %v, want after %v)", got, ranAt)
			}
		})
	})

	t.Run("landing_infra", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d, fp, _ := infraDaemon(t, infraTargets(t), &fakeProber{versions: map[string]error{}})
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingInfra: &LandingInfraConfig{Enabled: &on}}}
			}
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			if !strings.Contains(reload(cfg(true)), "patrol landing_infra"+onLine) {
				t.Error("reload to on logged no landing_infra line")
			}
			d.triggerLandingInfraProbe()
			synctest.Wait()
			if len(fp.bases) != 1 {
				t.Fatalf("a tick after the reload to on asked the version probe %d times, want one pass", len(fp.bases))
			}
			reload(cfg(false))
			d.triggerLandingInfraProbe()
			synctest.Wait()
			if len(fp.bases) != 1 {
				t.Errorf("a tick after the reload to off probed again: %d version probes, want still 1", len(fp.bases))
			}
		})
	})

	t.Run("scheduled_maintenance", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d, rec := staleGCTestDaemon(t, t.TempDir())
			f := withGCFakes(t, d)
			f.sizes = map[string]gcMeasure{"gt": {633 * mib, 300 * mib}}
			recordRun(t, d, "gt", 12, 300*mib)
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{ScheduledMaintenance: &ScheduledMaintenanceConfig{Enabled: on}}}
			}
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			if !strings.Contains(reload(gcModeConfig()), "patrol scheduled_maintenance"+onLine) {
				t.Error("reload to on logged no scheduled_maintenance line")
			}
			d.runScheduledMaintenance()
			synctest.Wait()
			if n := len(rec.Escalations()); n != 1 {
				t.Fatalf("a tick after the reload to on raised %d alerts, want the stale gt alert alone", n)
			}
			reload(cfg(false))
			// hq goes stale only now: a tick that still ran the patrol would alert it.
			f.sizes["hq"] = gcMeasure{631 * mib, 500 * mib}
			recordRun(t, d, "hq", 12, 500*mib)
			d.runScheduledMaintenance()
			synctest.Wait()
			if n := len(rec.Escalations()); n != 1 {
				t.Errorf("a tick after the reload to off raised an alert: %d alerts, want still 1", n)
			}
		})
	})
}
