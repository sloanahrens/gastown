package daemon

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// parkStepsWiringCycle starts a cycle over gt and hq; failArchive fails gt's
// archive read, townErr is the town-state step's result, and deferGC defers it.
func parkStepsWiringCycle(t *testing.T, failArchive bool, townErr error, deferGC bool) (*Daemon, *gcFakes, *bytes.Buffer) {
	t.Helper()
	d, f, logs, _ := reconcilerStartDaemon(t, func(d *Daemon) {
		root := t.TempDir()
		d.patrolConfig.Patrols.ScheduledMaintenance = &ScheduledMaintenanceConfig{ArchiveDir: root, TownStateBackupRoot: &root}
		d.maint.archiveRead = func(_ context.Context, _ *Daemon, db string, _ map[string]struct{}) ([]archiveCommit, error) {
			if failArchive && db == "gt" {
				return nil, errors.New("the dolt_log read failed")
			}
			return nil, nil
		}
		d.maint.archiveEventsRead = func(context.Context, *Daemon, string, string) (archiveEvents, error) {
			return archiveEvents{}, nil
		}
		d.townStateNightlyStep = func(string, time.Time) error { return townErr }
	})
	f.sizes = map[string]gcMeasure{"gt": {mib, mib}, "hq": {mib, mib}}
	if deferGC {
		f.quietUntil = 0
	}
	obs := []reconcile.Observation{
		{Duty: config.ReconcilerDutyArchive, Verdict: reconcile.VerdictDue}, {Duty: config.ReconcilerDutyTownState, Verdict: reconcile.VerdictDue},
	}
	if err := WriteDutyState(d.config.TownRoot, gcTestNow, obs, nil); err != nil {
		t.Fatalf("seed the duty record: %v", err)
	}
	if !d.reconcilerStartCycle(gcTestNow, obs) {
		t.Fatal("reconcilerStartCycle() = false, want a cycle")
	}
	return d, f, logs
}

// TestReconcilerParkStepsWiringArchive: a failed archive parks its duty (gt-ebtwbh).
func TestReconcilerParkStepsWiringArchive(t *testing.T) {
	t.Parallel()
	d, _, _ := parkStepsWiringCycle(t, true, nil, false)
	got, err := DutyParked(d.config.TownRoot, config.ReconcilerDutyArchive)
	if err != nil || got == nil || !got.Since.Equal(gcTestNow) || !strings.Contains(got.Reason, "the dolt_log read failed") {
		t.Errorf("archive parked = %+v, %v; want parked at %v for the archive error", got, err, gcTestNow)
	}
	assertRunning(t, d.config.TownRoot, config.ReconcilerDutyTownState)
}

// TestReconcilerParkStepsWiringTownState: a failed town-state step parks its duty.
func TestReconcilerParkStepsWiringTownState(t *testing.T) {
	t.Parallel()
	d, _, _ := parkStepsWiringCycle(t, false, errors.New("the night failed"), false)
	got, err := DutyParked(d.config.TownRoot, config.ReconcilerDutyTownState)
	if err != nil || got == nil || !got.Since.Equal(gcTestNow) {
		t.Errorf("town_state parked = %+v, %v; want parked at %v", got, err, gcTestNow)
	}
	assertRunning(t, d.config.TownRoot, config.ReconcilerDutyArchive)
}

// TestReconcilerParkStepsWiringDeferred: a deferred cycle still parks its archive duty.
func TestReconcilerParkStepsWiringDeferred(t *testing.T) {
	t.Parallel()
	d, _, logs := parkStepsWiringCycle(t, true, nil, true)
	got, err := DutyParked(d.config.TownRoot, config.ReconcilerDutyArchive)
	if err != nil || got == nil {
		t.Errorf("archive parked = %+v, %v; want parked after a deferred cycle", got, err)
	}
	if !strings.Contains(logs.String(), "deferring gc") {
		t.Errorf("log = %q, want the gc deferral this case asks for", logs.String())
	}
}
