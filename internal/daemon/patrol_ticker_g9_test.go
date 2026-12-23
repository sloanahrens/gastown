package daemon

import (
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	agentconfig "github.com/steveyegge/gastown/internal/config"
)

// With outbox_poll, rework_numbers and image_pin_layers off at start, each
// helper still makes the patrol's ticker, so a reload that switches the patrol
// on runs it from the next tick (gt-7j5ueq). Each row makes the ticker with the
// patrol off and stops it without waiting on it.
func TestPatrolTickerGroup9(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		off    *PatrolsConfig
		start  func(*Daemon) (<-chan time.Time, func())
	}{
		{"outbox_poll", &PatrolsConfig{OutboxPoll: &agentconfig.OutboxPollConfig{Enabled: false}}, (*Daemon).startOutboxPollTicker},
		{"rework_numbers", &PatrolsConfig{ReworkNumbers: &agentconfig.ReworkNumbersConfig{Enabled: false}}, (*Daemon).startReworkNumbersTicker},
		{"image_pin_layers", &PatrolsConfig{ImagePinLayers: &agentconfig.ImagePinLayersConfig{Enabled: false}}, (*Daemon).startImagePinLayersTicker},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{
				config:       &Config{TownRoot: t.TempDir()},
				logger:       discardLogger,
				clock:        clockwork.NewFakeClockAt(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)),
				patrolConfig: &DaemonPatrolConfig{Patrols: row.off},
			}
			if d.isPatrolActive(row.patrol) {
				t.Fatalf("%s is on in the config, so the row does not start it off", row.patrol)
			}
			ticks, stop := row.start(d)
			if ticks == nil || stop == nil {
				t.Fatalf("the %s helper made no ticker with the patrol off", row.patrol)
			}
			stop()
		})
	}
}

// TestPatrolTickerReloadGroup9: a reload switches outbox_poll, rework_numbers and image_pin_layers on, off and on again, and the next tick reaches its effect only while it is on (gt-3kvf8q, gt-77l73b).
func TestPatrolTickerReloadGroup9(t *testing.T) {
	t.Parallel()
	const onLine = " is switched on by this reload: its ticker exists, so it runs from the next tick"

	t.Run("outbox_poll", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := outboxPollTestDaemon(t, false, io.Discard)
			var reached atomic.Int32
			d.outboxPollTick = func(context.Context) error {
				reached.Add(1)
				return nil
			}
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{OutboxPoll: &agentconfig.OutboxPollConfig{Enabled: on}}}
			}
			reload := group3Reload(t, d)
			if !strings.Contains(reload(cfg(true)), "patrol outbox_poll"+onLine) {
				t.Error("reload to on logged no outbox_poll line")
			}
			d.triggerOutboxPoll()
			synctest.Wait()
			if n := reached.Load(); n != 1 {
				t.Fatalf("a tick after the reload to on reached the seam %d times, want 1", n)
			}
			// outbox_poll's trigger reads no due gate or last run, so the off tick needs no clock advance: only the patrol's state decides.
			reload(cfg(false))
			d.triggerOutboxPoll()
			synctest.Wait()
			if n := reached.Load(); n != 1 {
				t.Errorf("a tick after the reload to off reached the seam: %d times, want still 1", n)
			}
			reload(cfg(true))
			d.triggerOutboxPoll()
			synctest.Wait()
			if n := reached.Load(); n != 2 {
				t.Errorf("a tick after the reload on again reached the seam %d times, want 2", n)
			}
		})
	})

	t.Run("rework_numbers", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			clk := clockwork.NewFakeClockAt(reworkProgramNow())
			d := reworkNumbersTestDaemon(t, t.TempDir(), io.Discard)
			d.clock = clk
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{ReworkNumbers: &agentconfig.ReworkNumbersConfig{Enabled: on}}}
			}
			d.patrolConfig = cfg(false)
			var reads int
			d.reworkNumbersStepFor = reworkProgramSource(t, &reads)
			reload := group3Reload(t, d)
			// Off with no last-run record, so this tick is due: only the patrol being off keeps it from reading.
			d.triggerReworkNumbers()
			synctest.Wait()
			if reads != 0 {
				t.Fatalf("a tick before the reload to on read the ledgers %d times, want 0", reads)
			}
			if !strings.Contains(reload(cfg(true)), "patrol rework_numbers"+onLine) {
				t.Error("reload to on logged no rework_numbers line")
			}
			d.triggerReworkNumbers()
			synctest.Wait()
			if reads != 1 {
				t.Fatalf("a tick after the reload to on read the ledgers %d times, want 1", reads)
			}
			// The due gate compares the last-run record's week with the clock's, so advance the fake clock a week: the next tick falls in a week the record does not name.
			reload(cfg(false))
			clk.Advance(7*24*time.Hour + time.Second)
			d.triggerReworkNumbers()
			synctest.Wait()
			if reads != 1 {
				t.Errorf("a tick after the reload to off read the ledgers %d times, want still 1", reads)
			}
			reload(cfg(true))
			d.triggerReworkNumbers()
			synctest.Wait()
			if reads != 2 {
				t.Errorf("a tick after the reload on again read the ledgers %d times, want 2", reads)
			}
		})
	})

	t.Run("image_pin_layers", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			clk := clockwork.NewFakeClockAt(imagePinDurabilityNoon(t, "2026-12-01"))
			d := imagePinDurabilityTestDaemon(t, t.TempDir(), io.Discard)
			d.clock = clk
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{ImagePinLayers: &agentconfig.ImagePinLayersConfig{Enabled: on}}}
			}
			d.patrolConfig = cfg(false)
			var calls atomic.Int32
			d.imagePinLayersRun = func(context.Context, time.Time) error {
				calls.Add(1)
				return nil
			}
			reload := group3Reload(t, d)
			// Off with no last-run record, so this tick is due: only the patrol being off keeps the check from running.
			d.triggerImagePinLayers()
			synctest.Wait()
			if n := calls.Load(); n != 0 {
				t.Fatalf("a tick before the reload to on ran the check %d times, want 0", n)
			}
			if !strings.Contains(reload(cfg(true)), "patrol image_pin_layers"+onLine) {
				t.Error("reload to on logged no image_pin_layers line")
			}
			d.triggerImagePinLayers()
			synctest.Wait()
			if n := calls.Load(); n != 1 {
				t.Fatalf("a tick after the reload to on ran the check %d times, want 1", n)
			}
			// The day record names the run's day, so advance the fake clock a day: the next tick falls on a day the record does not name.
			reload(cfg(false))
			clk.Advance(24*time.Hour + time.Second)
			d.triggerImagePinLayers()
			synctest.Wait()
			if n := calls.Load(); n != 1 {
				t.Errorf("a tick after the reload to off ran the check: %d times, want still 1", n)
			}
			// No further advance: the off tick was due, so this one runs only because the patrol is on again.
			reload(cfg(true))
			d.triggerImagePinLayers()
			synctest.Wait()
			if n := calls.Load(); n != 2 {
				t.Errorf("a tick after the reload on again ran the check %d times, want 2", n)
			}
		})
	})
}
