package daemon

import (
	"context"
	"slices"
	"testing"
	"time"
)

// TestMaintenanceCycleNamesItsStep: each maintenance step reads its own name
// while it runs, and the name is empty once the cycle ends, even on a failed backup.
func TestMaintenanceCycleNamesItsStep(t *testing.T) {
	t.Parallel()
	for _, backupErr := range []error{nil, context.DeadlineExceeded} {
		d, _ := gcTestDaemon(t)
		f := withGCFakes(t, d)
		d.patrolConfig = archiveConfig(t.TempDir())
		d.patrolConfig.Patrols.ScheduledMaintenance.TownStateBackupRoot = nightlyRoot(t.TempDir())
		withArchiveFakes(d, f, nil, nil)
		f.sizes, f.backupErr["hq"] = map[string]gcMeasure{"hq": {mib, mib}}, backupErr
		var seen []string
		note := func(step string) { seen = append(seen, step+"="+d.maintenanceRunningStep()) }
		d.maint.archiveRead = func(context.Context, *Daemon, string, map[string]struct{}) ([]archiveCommit, error) {
			note("archive")
			return nil, nil
		}
		d.maint.backupRoot = func() (string, error) { note("backup"); return f.backupRoot, nil }
		d.townStateNightlyStep = func(string, time.Time) error { note("town-state backup"); return nil }
		d.maint.gcExec = func(context.Context, *Daemon, string) error { note("gc"); return nil }
		d.maintenanceGCRunning.Store(true)
		d.dispatchMaintenanceGC([]string{"hq"}, true, false)
		want := []string{"archive=archive", "backup=backup", "town-state backup=town-state backup", "gc=gc"}
		if backupErr != nil {
			want = want[:3]
		}
		if !slices.Equal(seen, want) {
			t.Errorf("backup error %v: steps read %v, want %v", backupErr, seen, want)
		}
		if got := d.maintenanceRunningStep(); got != "" {
			t.Errorf("backup error %v: after the cycle the step = %q, want empty", backupErr, got)
		}
	}
}
