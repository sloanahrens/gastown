package daemon

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
)

// With disk_maintenance and cloud_check off at start, startTickerGroup4 still
// makes each ticker, so a reload that switches the patrol on runs it from the
// next tick. Both are opt-in and have no section here, so both are off. Each row
// reads only its own channel and waits on none of them.
func TestPatrolTickerGroup4(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		pick   func(startTickerGroup4Chans) <-chan time.Time
	}{
		{"disk_maintenance", func(c startTickerGroup4Chans) <-chan time.Time { return c.diskMaint }},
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

// The daemon makes no hm_sync ticker, even with the block on: the hm-sync plugin
// runs the sync, so startTickerGroup4 never asks patrolTicker for one.
func TestStartTickerGroup4MakesNoHMSyncTicker(t *testing.T) {
	t.Parallel()
	d, _, _ := hmSyncTestDaemon(t, hmSyncConfig(true, "30m", "hm"))
	_, stop := d.startTickerGroup4(d.patrol())
	defer stop()
	if c, ok := d.runningTickerCadences()["hm_sync"]; ok {
		t.Errorf("startTickerGroup4 made an hm_sync ticker at cadence %v, want none", c)
	}
}

// A reload to on logs the next-tick line and the next tick runs the pass; a reload
// to off then does nothing on the next tick, and a reload on again runs it (gt-2xzsts).
func TestPatrolTickerReloadGroup4(t *testing.T) {
	t.Parallel()
	t.Run("disk_maintenance", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d, _, f := diskMaintTestDaemon(t)
			// The trigger reads this injected clock, so it follows the bubble's elapsed time and a Sleep moves it past the daily gap.
			start := time.Now()
			d.diskMaint.now = func() time.Time { return diskMaintNow.Add(time.Since(start)) }
			cfg := func(on bool) *DaemonPatrolConfig {
				c := diskMaintEnabled("", "")
				c.Patrols.DiskMaintenance.Enabled = on
				c.Patrols.DiskMaintenance.SweepRunsPruneInterval = "1000h"
				return c
			}
			effects := func() int { return len(f.target.policies) + len(f.target.applied) }
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			if !strings.Contains(reload(cfg(true)), "patrol disk_maintenance is switched on by this reload: its ticker exists, so it runs from the next tick") {
				t.Error("reload to on logged no disk_maintenance line")
			}
			d.runDiskMaintenance()
			synctest.Wait()
			if got := effects(); got != 1 {
				t.Fatalf("a tick after the reload to on reached the effect %d times, want once", got)
			}

			reload(cfg(false))
			// The daily pass is due by maintenanceCycleGap since its last run, so advance past it: a tick still finding the patrol on would run a pass.
			time.Sleep(maintenanceCycleGap + time.Second) //testpolicy:allow no-sleep — inside the synctest bubble this advances the fake clock
			d.runDiskMaintenance()
			synctest.Wait()
			if got := effects(); got != 1 {
				t.Errorf("a tick after the reload to off reached the effect: %d times, want still 1", got)
			}

			reload(cfg(true))
			d.runDiskMaintenance()
			synctest.Wait()
			if got := effects(); got != 2 {
				t.Errorf("a tick after the reload on again reached the effect %d times, want 2", got)
			}
		})
	})
	t.Run("cloud_check", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			key, stat := cloudCheckPresentKey()
			d, _, f := cloudCheckTestDaemon(t, cloudCheckConfig(false, "10m", "", key),
				func(*agentconfig.CloudCheckConfig) string { return key }, stat)
			// The trigger reads the injected clock, so it follows the bubble's elapsed time and a Sleep moves it past the 10m interval since the last check ended.
			start := time.Now()
			d.cloudCheck.now = func() time.Time { return cloudCheckNow.Add(time.Since(start)) }
			cfg := func(on bool) *DaemonPatrolConfig { return cloudCheckConfig(on, "10m", "", key) }
			effects := func() int { return len(f.calls) }
			reload := group3Reload(t, d)
			if !strings.Contains(reload(cfg(true)), "patrol cloud_check is switched on by this reload: its ticker exists, so it runs from the next tick") {
				t.Error("reload to on logged no cloud_check line")
			}
			d.runCloudCheckPatrol()
			synctest.Wait()
			if got := effects(); got != 1 {
				t.Fatalf("a tick after the reload to on ran %d checks, want once", got)
			}

			reload(cfg(false))
			// The check is due once 10m has passed since the last one ended: advance past it, so a tick still finding the patrol on would run a check.
			time.Sleep(10*time.Minute + time.Second) //testpolicy:allow no-sleep — inside the synctest bubble this advances the fake clock
			d.runCloudCheckPatrol()
			synctest.Wait()
			if got := effects(); got != 1 {
				t.Errorf("a tick after the reload to off ran a check: %d checks, want still 1", got)
			}

			reload(cfg(true))
			d.runCloudCheckPatrol()
			synctest.Wait()
			if got := effects(); got != 2 {
				t.Errorf("a tick after the reload on again ran %d checks, want 2", got)
			}
		})
	})
}
