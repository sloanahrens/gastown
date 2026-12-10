package daemon

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
)

// A caller that already holds maintenanceGCRunning can dispatch a cycle
// without releasing it: dispatchMaintenanceGC runs the cycle, not taking the
// flag, and the dispatched func clears it when the cycle ends. The reconciler's
// start refuses while the flag is held and leaves it alone (gt-i09uqo, gt-d4ku52).
func TestDispatchMaintenanceGCDispatchesWhileCallerHoldsFlag(t *testing.T) {
	t.Parallel()
	d, logs := gcTestDaemon(t)
	withGCFakes(t, d)
	var dispatched int
	// Run the dispatched cycle inline so the test observes it finish, and count
	// it: the flag is cleared only by the cycle's own dispatched func.
	d.maint.dispatch = func(fn func()) {
		dispatched++
		fn()
	}

	d.maintenanceGCRunning.Store(true)
	d.dispatchMaintenanceGC([]string{"hq"}, true, false)

	if dispatched != 1 {
		t.Fatalf("dispatchMaintenanceGC dispatched %d cycle(s) while the caller held the flag, want 1", dispatched)
	}
	if d.maintenanceGCRunning.Load() {
		t.Error("maintenanceGCRunning is still set after the dispatched cycle ended")
	}

	d.maintenanceGCRunning.Store(true)
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{}}
	logs.Reset()
	if dueCycleStart(t, d) || !strings.Contains(logs.String(), "the maintenance flag is held by another maintenance task — skipping this tick") {
		t.Fatalf("the start beside a held flag logged %q, want the held-flag refusal", logs.String())
	}
	if dispatched != 1 {
		t.Errorf("a cycle was dispatched beside the running one: dispatches = %d, want still 1", dispatched)
	}
	if !d.maintenanceGCRunning.Load() {
		t.Error("the start cleared a flag it found already set")
	}
}

// TestDispatchMaintenanceGCBackupOnlyRunsNoGC: a backup-only dispatch archives
// each database, takes the Dolt backup, the town-state backup and the cycle end,
// and runs no gc; the same dispatch with the flag false still gc's, so an
// ignored flag shows (gt-g85o0q).
func TestDispatchMaintenanceGCBackupOnlyRunsNoGC(t *testing.T) {
	t.Parallel()
	d, logs := gcTestDaemon(t)
	f := withGCFakes(t, d)
	d.patrolConfig = archiveConfig(t.TempDir())
	d.patrolConfig.Patrols.ScheduledMaintenance.TownStateBackupRoot = nightlyRoot(t.TempDir())
	withArchiveFakes(d, f, nil, nil)
	var townSteps int
	d.townStateNightlyStep = func(string, time.Time) error { townSteps++; return nil }
	f.sizes = map[string]gcMeasure{"gt": {mib, mib}, "hq": {mib, mib}}
	databases := []string{"gt", "hq"}
	d.holdDuties([]string{config.ReconcilerDutyBackup})
	d.maintenanceGCRunning.Store(true)

	d.dispatchMaintenanceGC(databases, true, true)

	for _, db := range databases {
		archived, backedUp := slices.Index(f.events, "archive "+db), slices.Index(f.events, "backup "+db)
		if archived < 0 || backedUp < 0 || archived > backedUp {
			t.Errorf("events = %v: want %s archived before its backup", f.events, db)
		}
	}
	if townSteps != 1 {
		t.Errorf("town-state step ran %d time(s), want 1", townSteps)
	}
	if d.holdsDuty(config.ReconcilerDutyBackup) {
		t.Error("the held duty was not taken: reconcilerCycleEnded did not run")
	}
	if len(f.gcCalls) != 0 {
		t.Errorf("gc calls = %v, want none in a backup-only cycle", f.gcCalls)
	}
	if !strings.Contains(logs.String(), "scheduled_maintenance: backup-only cycle completed") {
		t.Errorf("log does not name the backup-only cycle:\n%s", logs.String())
	}

	d.holdDuties([]string{config.ReconcilerDutyBackup})
	d.maintenanceGCRunning.Store(true)
	d.dispatchMaintenanceGC(databases, true, false)

	if got, want := slices.Sorted(slices.Values(f.gcCalls)), slices.Sorted(slices.Values(databases)); !slices.Equal(got, want) {
		t.Errorf("gc calls = %v, want %v: a full cycle still gc's", got, want)
	}
}
