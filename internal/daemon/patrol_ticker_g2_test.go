package daemon

import (
	"log"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// With each of doctor_dog, compactor_dog and checkpoint_dog off at start,
// startTickerGroup2 still makes its ticker, so a reload that switches the patrol
// on runs it from the next tick. Each row reads only its own channel and waits
// on none of them.
func TestPatrolTickerGroup2(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		pick   func(startTickerGroup2Chans) <-chan time.Time
	}{
		{"doctor_dog", func(c startTickerGroup2Chans) <-chan time.Time { return c.doctorDog }},
		{"compactor_dog", func(c startTickerGroup2Chans) <-chan time.Time { return c.compactorDog }},
		{"checkpoint_dog", func(c startTickerGroup2Chans) <-chan time.Time { return c.checkpointDog }},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			// Every patrol is off: the config has no section for any of them and
			// container_off is empty.
			d := &Daemon{
				logger:       discardLogger,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{}},
			}
			chans, stop := d.startTickerGroup2(d.patrol())
			defer stop()
			if row.pick(chans) == nil {
				t.Fatalf("startTickerGroup2 made no %s ticker with the patrol off", row.patrol)
			}
		})
	}
}

// A reload that switches each group-2 patrol on logs the next-tick line and its
// next trigger reaches the effect once; a reload to off leaves no effect (gt-19bwy3).
func TestPatrolTickerReloadGroup2(t *testing.T) {
	t.Parallel()
	t.Run("doctor_dog", func(t *testing.T) {
		t.Parallel()
		logs := &lockedBuffer{}
		ran := 0
		d := newPollutionDaemon(t, nil)
		d.doctorDogProbesFn = func() doctorProbes { ran++; return healthyDoctorProbes() }
		checkGroup2Reload(t, d, logs, "doctor_dog", func(on bool) *PatrolsConfig { return &PatrolsConfig{DoctorDog: &DoctorDogConfig{Enabled: on}} }, d.onDoctorDogTick, func() int { return ran }, 0)
	})
	t.Run("compactor_dog", func(t *testing.T) {
		t.Parallel()
		logs := &lockedBuffer{}
		var ran atomic.Int32
		d := compactorDogTestDaemon(t.TempDir(), nil)
		d.compactorDogCycleFn = func() bool { ran.Add(1); return true }
		checkGroup2Reload(t, d, logs, "compactor_dog", func(on bool) *PatrolsConfig { return &PatrolsConfig{CompactorDog: &CompactorDogConfig{Enabled: on}} }, d.triggerCompactorDog, func() int { return int(ran.Load()) }, defaultCompactorDogInterval)
	})
	t.Run("checkpoint_dog", func(t *testing.T) {
		t.Parallel()
		logs := &lockedBuffer{}
		d := &Daemon{config: &Config{TownRoot: t.TempDir()}, dogFeedFn: noFeed}
		checkGroup2Reload(t, d, logs, "checkpoint_dog", func(on bool) *PatrolsConfig { return &PatrolsConfig{CheckpointDog: &CheckpointDogConfig{Enabled: on}} }, d.triggerCheckpointDog, func() int { return strings.Count(logs.String(), "checkpoint_dog: starting cycle") }, defaultCheckpointDogInterval)
	})
}

// checkGroup2Reload runs one group-2 patrol's reload row from off: a reload to on
// logs the next-tick line and the next trigger reaches the effect once; a reload
// back to off leaves the next trigger with no effect, and a reload to on again
// reaches the effect a second time, proving the off tick was due-capable.
// interval is the patrol's due interval, or 0 when its trigger has no due check.
func checkGroup2Reload(t *testing.T, d *Daemon, logs *lockedBuffer, patrol string, section func(bool) *PatrolsConfig, trigger func(), effects func() int, interval time.Duration) {
	synctest.Test(t, func(t *testing.T) {
		d.logger = log.New(logs, "", 0)
		d.patrolConfig = &DaemonPatrolConfig{Patrols: section(false)}
		var next *DaemonPatrolConfig
		d.seams.readPatrolConfig = func(string) (*DaemonPatrolConfig, error) { return next, nil }
		reload := func(on bool) string { // returns the log this reload wrote
			before := len(logs.String())
			next = &DaemonPatrolConfig{Patrols: section(on)}
			writeReloadSettings(t, filepath.Join(d.config.TownRoot, "settings", "config.json"), next)
			patrolConfigStep(t)(d)
			return logs.String()[before:]
		}
		pass := func() { trigger(); synctest.Wait() } // one tick, joined

		onLine := "patrol " + patrol + " is switched on by this reload: its ticker exists, so it runs from the next tick"
		if out := reload(true); !strings.Contains(out, onLine) {
			t.Errorf("reload to on logged %q, want the %s next-tick line", out, patrol)
		}
		pass()
		if got := effects(); got != 1 {
			t.Fatalf("a tick after the reload to on reached the effect %d times, want 1", got)
		}

		if interval > 0 {
			// The patrol is due again at the off tick because both triggers measure due-ness from a last run recorded by the on tick.
			time.Sleep(interval + time.Second) //testpolicy:allow no-sleep — inside the synctest bubble this advances the fake clock
		}
		reload(false)
		pass()
		if got := effects(); got != 1 {
			t.Errorf("a tick after the reload to off reached the effect %d times, want 1 (unchanged)", got)
		}
		reload(true)
		pass()
		if got := effects(); got != 2 {
			t.Errorf("a tick after the second reload to on reached the effect %d times, want 2", got)
		}
	})
}
