package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doltpause"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// parkWiringDaemon is a live reconciler daemon on the gc fakes whose duty
// record holds backup, with a due backup observation to start a cycle for.
func parkWiringDaemon(t *testing.T) (*Daemon, *gcFakes, []reconcile.Observation) {
	t.Helper()
	d, f, _, _ := reconcilerStartDaemon(t, nil)
	f.sizes = map[string]gcMeasure{"hq": {mib, mib}}
	seedDutyRecord(t, d.config.TownRoot, gcTestNow)
	return d, f, []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}
}

// TestReconcilerParkWiringFailedCycle: a reconciler-started cycle whose backup
// fails parks its due duty at the failure time and holds none after.
func TestReconcilerParkWiringFailedCycle(t *testing.T) {
	t.Parallel()
	d, f, obs := parkWiringDaemon(t)
	f.backupErr = map[string]error{"hq": errors.New("the backup failed")}

	if !d.reconcilerStartCycle(gcTestNow, obs) {
		t.Fatal("reconcilerStartCycle() = false, want it to start a cycle")
	}
	got, err := DutyParked(d.config.TownRoot, config.ReconcilerDutyBackup)
	if err != nil || got == nil || !got.Since.Equal(gcTestNow) || got.Reason != "the backup failed" {
		t.Errorf("backup parked = %+v, %v; want since %v for %q", got, err, gcTestNow, "the backup failed")
	}
	if held := d.takeHeldDuties(); len(held) != 0 {
		t.Errorf("held after the cycle = %v, want empty", held)
	}
}

// TestReconcilerParkWiringDeferred: a deferred reconciler cycle parks nothing
// and leaves no held duty.
func TestReconcilerParkWiringDeferred(t *testing.T) {
	t.Parallel()
	d, f, obs := parkWiringDaemon(t)
	f.foreignPause = &doltpause.Marker{Actor: "operator", Reason: "manual restore", Until: gcTestNow.Add(time.Hour)}

	if !d.reconcilerStartCycle(gcTestNow, obs) {
		t.Fatal("reconcilerStartCycle() = false, want it to start a cycle")
	}
	if got, err := DutyParked(d.config.TownRoot, config.ReconcilerDutyBackup); err != nil || got != nil {
		t.Errorf("backup parked = %+v, %v; want running", got, err)
	}
	if held := d.takeHeldDuties(); len(held) != 0 {
		t.Errorf("held after the cycle = %v, want empty", held)
	}
}

// TestReconcilerParkWiringBackupNotHeldSoNotParked: a cycle that does not hold
// the backup duty parks nothing for a backup failure (gt-d4ku52).
func TestReconcilerParkWiringBackupNotHeldSoNotParked(t *testing.T) {
	t.Parallel()
	d, f, logs, _ := reconcilerStartDaemon(t, nil)
	f.sizes = map[string]gcMeasure{"hq": {mib, mib}}
	seedDutyRecord(t, d.config.TownRoot, gcTestNow)
	f.backupErr = map[string]error{"hq": errors.New("the backup failed")}

	if started := dueCycleStart(t, d); !started || len(f.backupCalls) != 1 || f.backupCalls[0] != "hq" {
		t.Fatalf("started = %v, backup step ran for %v, want true and [hq]: %s", started, f.backupCalls, logs)
	}
	if got, err := DutyParked(d.config.TownRoot, config.ReconcilerDutyBackup); err != nil || got != nil {
		t.Errorf("backup parked = %+v, %v; want running", got, err)
	}
	if held := d.takeHeldDuties(); len(held) != 0 {
		t.Errorf("held after the cycle = %v, want empty", held)
	}
}
