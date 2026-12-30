package daemon

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	townreport "github.com/steveyegge/gastown/internal/report"
)

// With spec_dispatch and overseer_report off at start, startTickerGroup5 still
// makes each ticker, so a reload that switches the patrol on runs it from the
// next tick. Each row reads only its own channel.
func TestPatrolTickerGroup5(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		pick   func(startTickerGroup5Chans) <-chan time.Time
	}{
		{"spec_dispatch", func(c startTickerGroup5Chans) <-chan time.Time { return c.specDispatch }},
		{"overseer_report", func(c startTickerGroup5Chans) <-chan time.Time { return c.overseerReport }},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			// spec_dispatch defaults on, so every row turns it off.
			off := false
			d := &Daemon{
				logger:       discardLogger,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{SpecDispatch: &SpecDispatchConfig{Enabled: &off}}},
			}
			chans, stop := d.startTickerGroup5(d.patrol())
			defer stop()
			if row.pick(chans) == nil {
				t.Fatalf("startTickerGroup5 made no %s ticker with the patrol off", row.patrol)
			}
		})
	}
}

// A reload that switches spec_dispatch or overseer_report on runs its pass at the next tick, off stops it, and on again runs it again (gt-7ir1w8).
func TestPatrolTickerReloadGroup5(t *testing.T) {
	t.Parallel()
	t.Run("spec_dispatch", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			fake := newFakeCLI(nil)
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, ctx: t.Context(), logger: discardLogger, execCmd: fake.run}
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{SpecDispatch: &SpecDispatchConfig{Enabled: &on}}}
			}
			// spec_dispatch defaults on, so the start config turns it off. Its trigger reads no last run or interval (its start and bound read the clock, which the bubble makes harmless), so there is no clock advance: a trigger with the patrol on starts a tick at once.
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			logs := &lockedBuffer{}
			d.logger = log.New(logs, "", 0)
			if d.triggerSpecDispatch() {
				t.Fatalf("a tick started with the patrol off; log:\n%s", logs.String())
			}
			synctest.Wait()
			if n := len(fake.argvs("spec", "dispatch")); n != 0 {
				t.Fatalf("a tick with the patrol off reached spec dispatch %d times, want none; log:\n%s", n, logs.String())
			}
			reload(cfg(true))
			if !strings.Contains(logs.String(), "patrol spec_dispatch is switched on by this reload: its ticker exists, so it runs from the next tick") {
				t.Errorf("reload to on logged no spec_dispatch next-tick line; log:\n%s", logs.String())
			}
			if !d.triggerSpecDispatch() {
				t.Fatalf("a tick after the reload to on did not start; log:\n%s", logs.String())
			}
			synctest.Wait()
			if n := len(fake.argvs("spec", "dispatch")); n != 1 {
				t.Fatalf("a tick after the reload to on reached spec dispatch %d times, want one; log:\n%s", n, logs.String())
			}
			reload(cfg(false))
			if d.triggerSpecDispatch() {
				t.Fatalf("a tick started after the reload to off; log:\n%s", logs.String())
			}
			synctest.Wait()
			if n := len(fake.argvs("spec", "dispatch")); n != 1 {
				t.Errorf("a tick after the reload to off reached spec dispatch %d times, want still 1; log:\n%s", n, logs.String())
			}
			reload(cfg(true))
			if !d.triggerSpecDispatch() {
				t.Fatalf("a tick after the reload to on again did not start; log:\n%s", logs.String())
			}
			synctest.Wait()
			if n := len(fake.argvs("spec", "dispatch")); n != 2 {
				t.Errorf("a tick after the reload to on again reached spec dispatch %d times, want 2; log:\n%s", n, logs.String())
			}
		})
	})

	t.Run("overseer_report", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// The fixture is the off-tick row's: a 20:00 report is on file, so the 20:15 slot is due. A tick writes its slot's report, so that file is the effect.
			w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
			w.seedReport(t, "20261014T200000Z")
			d := &Daemon{config: &Config{TownRoot: w.town}, logger: discardLogger, overseerReportSeams: w.seams()}
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverseerReport: &OverseerReportConfig{Enabled: on}}}
			}
			wrote := func(stamp string) bool {
				_, err := os.Stat(filepath.Join(townreport.ReportsDir(w.town), stamp+".md"))
				return err == nil
			}
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			d.triggerOverseerReport()
			synctest.Wait()
			if wrote("20261014T201500Z") {
				t.Fatal("a tick with the patrol off wrote the 20:15 report")
			}
			if !strings.Contains(reload(cfg(true)), "patrol overseer_report is switched on by this reload: its ticker exists, so it runs from the next tick") {
				t.Error("reload to on logged no overseer_report next-tick line")
			}
			d.triggerOverseerReport()
			synctest.Wait()
			if !wrote("20261014T201500Z") {
				t.Fatal("a tick after the reload to on wrote no 20:15 report")
			}
			reload(cfg(false))
			// overseer_report reads no persisted last run: it is due while its slot has no report, and its clock is the injected w.now, so w.now moves past the 15m slot.
			w.now = w.now.Add(defaultOverseerReportInterval + time.Second)
			d.triggerOverseerReport()
			synctest.Wait()
			if wrote("20261014T203000Z") {
				t.Error("a tick after the reload to off wrote the 20:30 report")
			}
			reload(cfg(true))
			d.triggerOverseerReport()
			synctest.Wait()
			if !wrote("20261014T203000Z") {
				t.Error("a tick after the reload to on again wrote no 20:30 report")
			}
		})
	})
}
