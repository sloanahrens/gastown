package daemon

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/reconcile"
	"github.com/steveyegge/gastown/internal/update"
)

// outsideRequestNow is mid-afternoon, hours after a 03:00 window closed.
var outsideRequestNow = time.Date(2026, 10, 1, 14, 0, 0, 0, time.UTC)

// maintenanceWindowAt is a patrol config whose maintenance window starts at
// window.
func maintenanceWindowAt(window string) *DaemonPatrolConfig {
	return &DaemonPatrolConfig{
		Type: "daemon-patrol-config", Version: 1,
		Patrols: &PatrolsConfig{
			ScheduledMaintenance: &ScheduledMaintenanceConfig{Enabled: true, Window: window},
		},
	}
}

// requestDaemon is a daemon on a 03:00 window with one database, gc'd two
// hours before now against an empty old-gen baseline, so a cycle that runs
// finds it due.
func requestDaemon(t *testing.T, now time.Time) (*Daemon, *gcFakes) {
	d, f, _ := requestDaemonWithLogs(t, now)
	return d, f
}

// requestDaemonWithLogs is requestDaemon plus the daemon's log buffer.
func requestDaemonWithLogs(t *testing.T, now time.Time) (*Daemon, *gcFakes, *bytes.Buffer) {
	t.Helper()
	d, logs := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.sizes = map[string]gcMeasure{"hq": {631 * mib, 500 * mib}}
	d.patrolConfig = maintenanceWindowAt("03:00")
	d.maint.now = func() time.Time { return now }
	recordCatchUpGC(t, d, "hq", now.Add(-2*time.Hour))
	return d, f, logs
}

// recordCatchUpGC seeds a database's last patrol gc at.
func recordCatchUpGC(t *testing.T, d *Daemon, db string, at time.Time) {
	t.Helper()
	if err := recordMaintenanceGCRun(d.config.TownRoot, db, gcMeasure{}, gcMeasure{}, at); err != nil {
		t.Fatal(err)
	}
}

// dueCycleTick runs the production tick and then starts the maintenance cycle
// the way the reconciler does (gt-auuivw). The tick's per-tick work (the
// stale-gc check, the squash check) runs exactly as production runs it.
// Running the whole tick is intended here: a test that wants only the cycle
// uses dueCycleStart.
func dueCycleTick(t *testing.T, d *Daemon) {
	t.Helper()
	d.runScheduledMaintenance()
	dueCycleStart(t, d)
}

// dueCycleStart starts the maintenance cycle the way the reconciler does,
// without the tick's per-tick work (gt-auuivw). The cycle is started by
// reconcilerStartCycle, which lists the databases and dispatches it. The
// observation it starts for is one overdue archive duty: no backup night on
// disk settles that duty, so a test that seeds tonight's backup still starts
// its cycle. The reconciler patrol is made live by setting only Enabled and
// Shadow on d.patrolConfig's reconciler block, leaving the test's other
// settings in place. The duty record the reconciler pass writes before starting
// is recorded here, holding this one archive observation and nothing else,
// since reconcilerStartable refuses a duty the record does not hold. It reports
// whether reconcilerStartCycle dispatched a cycle, so a test asserting a
// negative outcome can refuse to pass when no cycle started.
func dueCycleStart(t *testing.T, d *Daemon) bool {
	t.Helper()
	if d.patrolConfig == nil || d.patrolConfig.Patrols == nil {
		t.Fatal("dueCycleStart needs a patrol config with patrols; none was set")
	}
	live := false
	if d.patrolConfig.Patrols.Reconciler == nil {
		d.patrolConfig.Patrols.Reconciler = &config.ReconcilerConfig{}
	}
	d.patrolConfig.Patrols.Reconciler.Enabled = true
	d.patrolConfig.Patrols.Reconciler.Shadow = &live
	now := d.maintenance().now()
	obs := []reconcile.Observation{{Duty: config.ReconcilerDutyArchive, Verdict: reconcile.VerdictOverdue}}
	if err := WriteDutyState(d.config.TownRoot, now, obs, nil); err != nil {
		t.Fatalf("record the archive duty the reconciler starts from: %v", err)
	}
	return d.reconcilerStartCycle(now, obs)
}

// The retired maintenance request and result file names, spelled as literals
// so these tests name the files directly instead of through the path helpers
// the deletion bead removes.
const (
	retiredRequestName = "maintenance-request"
	retiredResultName  = "maintenance-result.json"
)

// writeRequestFile puts a request for runID in d's update directory.
func writeRequestFile(t *testing.T, d *Daemon, runID string, at time.Time) string {
	t.Helper()
	dir := update.Dir(d.config.TownRoot)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(update.RequestFile{RunID: runID, At: at})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, retiredRequestName)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
