package daemon

import (
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// With scheduled_slings, spec_dispatch and overseer_report off at start,
// startTickerGroup5 still makes each ticker, so a reload that switches the
// patrol on runs it from the next tick. Each row reads only its own channel.
func TestPatrolTickerGroup5(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		pick   func(startTickerGroup5Chans) <-chan time.Time
	}{
		{"scheduled_slings", func(c startTickerGroup5Chans) <-chan time.Time { return c.scheduledSlings }},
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

// A reload that switches scheduled_slings on runs its pass at the next tick, off
// stops it, and on again runs it again (gt-7ir1w8).
func TestPatrolTickerReloadGroup5(t *testing.T) {
	t.Parallel()
	t.Run("scheduled_slings", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := &fakeScheduledRunner{createID: "gt-run1", now: time.Now()}
			d, _ := newScheduledTestDaemon(t, []ScheduledSlingEntry{docAuditEntry}, f)
			d.doltServer = shuttingDownTestManager(t, d, new(atomic.Int32))
			cfg := func(on bool) *DaemonPatrolConfig {
				return &DaemonPatrolConfig{Patrols: &PatrolsConfig{ScheduledSlings: &ScheduledSlingsConfig{Enabled: on, Entries: []ScheduledSlingEntry{docAuditEntry}}}}
			}
			d.patrolConfig = cfg(false)
			reload := group3Reload(t, d)
			// A fresh fixture has no run bead, so this off tick is due: a patrol on would sling.
			d.triggerScheduledSlings()
			synctest.Wait()
			if n := len(f.slungIDs); n != 0 {
				t.Fatalf("a tick with the patrol off slung %d runs, want none", n)
			}
			if !strings.Contains(reload(cfg(true)), "patrol scheduled_slings is switched on by this reload: its ticker exists, so it runs from the next tick") {
				t.Error("reload to on logged no scheduled_slings next-tick line")
			}
			d.triggerScheduledSlings()
			synctest.Wait()
			if n := len(f.slungIDs); n != 1 {
				t.Fatalf("a tick after the reload to on slung %d runs, want one", n)
			}
			f.setStatus(f.createID, "closed") // the last run is read from bead history against time.Now(): the clock moves past the interval below, so a patrol on would be due
			reload(cfg(false))
			time.Sleep(scheduledSlingInterval(docAuditEntry) + time.Second) //testpolicy:allow no-sleep — inside the synctest bubble this advances the fake clock
			d.triggerScheduledSlings()
			synctest.Wait()
			if n := len(f.slungIDs); n != 1 {
				t.Errorf("a tick after the reload to off slung %d runs, want still 1", n)
			}
			reload(cfg(true))
			d.triggerScheduledSlings()
			synctest.Wait()
			if n := len(f.slungIDs); n != 2 {
				t.Errorf("a tick after the reload to on again slung %d runs, want 2", n)
			}
		})
	})
}
