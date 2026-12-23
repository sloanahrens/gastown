package daemon

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/deepseekbalance"
)

// With image_pins, sandbox_sampler and deepseek_balance off at start, each
// helper still makes the patrol's ticker, so a reload that switches the patrol
// on runs it from the next tick (gt-1swg7k). Each row uses the production
// ticker, with no seam, and stops the channel's ticker without waiting on it.
func TestPatrolTickerGroup7(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		off    *PatrolsConfig
		start  func(*Daemon) (<-chan time.Time, func())
	}{
		{"image_pins", &PatrolsConfig{ImagePins: &PatrolConfig{Enabled: false}}, (*Daemon).startImagePinsTicker},
		{"sandbox_sampler", &PatrolsConfig{SandboxSampler: &PatrolConfig{Enabled: false}}, (*Daemon).startSandboxSamplerTicker},
		{"deepseek_balance", &PatrolsConfig{DeepSeekBalance: &agentconfig.DeepSeekBalanceConfig{Enabled: false}}, (*Daemon).startDeepSeekBalanceTicker},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{
				logger:       discardLogger,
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

// TestPatrolTickerReloadGroup7: a reload to on logs the next-tick line and the next
// trigger reaches the patrol; a reload back to off leaves it with no effect; a
// reload to on again reaches it (gt-a7dfly). Later group-7 patrols sit beside image_pins.
func TestPatrolTickerReloadGroup7(t *testing.T) {
	t.Parallel()
	const onLine = " is switched on by this reload: its ticker exists, so it runs from the next tick"

	t.Run("image_pins", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := imagePinsTestDaemon(t, io.Discard)
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{ImagePins: &PatrolConfig{Enabled: on}}}
			}
			counts := &tickCounts{}
			d.newImagePinsSeams = func(context.Context) imagePinsTickSeams {
				return tickSeams(counts, d.clk().Now(), []ImagePinState{refreshPin("bd", pinBD, tipBD, 20)}, nil, &refreshStore{})
			}
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			if !strings.Contains(reload(cfg(true)), "patrol image_pins"+onLine) {
				t.Error("reload to on logged no image_pins line")
			}
			// The trigger reads no last run or interval and has no running guard, so
			// the off phases need no clock advance; the on check alone stops the pins read.
			d.triggerImagePins()
			synctest.Wait()
			if counts.pins != 1 {
				t.Fatalf("a tick after the reload to on read the pins %d times, want once", counts.pins)
			}
			reload(cfg(false))
			d.triggerImagePins()
			synctest.Wait()
			if counts.pins != 1 {
				t.Errorf("a tick after the reload to off read the pins: %d reads, want still 1", counts.pins)
			}
			reload(cfg(true))
			d.triggerImagePins()
			synctest.Wait()
			if counts.pins != 2 {
				t.Errorf("a tick after the reload to on again read the pins %d times, want 2", counts.pins)
			}
		})
	})

	t.Run("sandbox_sampler", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{SandboxSampler: &PatrolConfig{Enabled: on}}}
			}
			clock := clockwork.NewFakeClockAt(time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC))
			d, source, _ := newSandboxPatrolDaemon(t, t.TempDir(), clock, cfg(false))
			reload := group3Reload(t, d)
			if !strings.Contains(reload(cfg(true)), "patrol sandbox_sampler"+onLine) {
				t.Error("reload to on logged no sandbox_sampler line")
			}
			// The trigger reads no last run and no interval, so while the patrol is on
			// every call reads the seats: the off phases need no clock advance.
			d.triggerSandboxSampler()
			synctest.Wait()
			if source.ticks != 1 {
				t.Fatalf("a tick after the reload to on read the seats %d times, want once", source.ticks)
			}
			reload(cfg(false))
			d.triggerSandboxSampler()
			synctest.Wait()
			if source.ticks != 1 {
				t.Errorf("a tick after the reload to off read the seats: %d reads, want still 1", source.ticks)
			}
			reload(cfg(true))
			d.triggerSandboxSampler()
			synctest.Wait()
			if source.ticks != 2 {
				t.Errorf("a tick after the reload to on again read the seats %d times, want 2", source.ticks)
			}
		})
	})

	t.Run("deepseek_balance", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			keyFile := filepath.Join(t.TempDir(), "deepseek.env")
			if err := os.WriteFile(keyFile, []byte("DEEPSEEK_API_KEY=sk-reload-row\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{DeepSeekBalance: &agentconfig.DeepSeekBalanceConfig{Enabled: on, KeyFile: keyFile}}}
			}
			d := deepSeekBalanceTestDaemon(t, io.Discard, keyFile)
			fetches := &deepSeekBalanceFetches{reading: deepseekbalance.Sample{Total: 25}}
			d.newDeepSeekBalanceSeams = fetches.seams
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			if !strings.Contains(reload(cfg(true)), "patrol deepseek_balance"+onLine) {
				t.Error("reload to on logged no deepseek_balance line")
			}
			// The trigger reads no last run or interval, so every tick with the patrol on
			// fetches the balance: the off phases need no clock advance.
			d.triggerDeepSeekBalance()
			synctest.Wait()
			if got := len(fetches.keys); got != 1 {
				t.Fatalf("a tick after the reload to on fetched %d times, want once", got)
			}
			reload(cfg(false))
			d.triggerDeepSeekBalance()
			synctest.Wait()
			if got := len(fetches.keys); got != 1 {
				t.Errorf("a tick after the reload to off fetched: %d fetches, want still 1", got)
			}
			reload(cfg(true))
			d.triggerDeepSeekBalance()
			synctest.Wait()
			if got := len(fetches.keys); got != 2 {
				t.Errorf("a tick after the reload to on again fetched %d times, want 2", got)
			}
		})
	})
}
