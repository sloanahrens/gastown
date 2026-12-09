package daemon

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doltbackup"
)

func TestShouldRunMaintenanceCycle(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 2, 28, 3, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		lastRun time.Time
		want    bool
	}{
		{"never run before", time.Time{}, true},
		{"ran in yesterday's window", now.Add(-24*time.Hour + 5*time.Minute), true},
		{"ran 10 hours ago", now.Add(-10 * time.Hour), false},
		{"ran earlier in this window", now.Add(-30 * time.Minute), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := shouldRunMaintenanceCycle(now, tt.lastRun); got != tt.want {
				t.Errorf("shouldRunMaintenanceCycle(now, %v) = %v, want %v", tt.lastRun, got, tt.want)
			}
		})
	}
}

// A config that still sets the retired window key loads and names it; the
// tick's warning says the reconciler starts the cycle, not that the window is
// read for a deferral.
func TestScheduledMaintenanceWindowDeprecated(t *testing.T) {
	t.Parallel()
	var cfg DaemonPatrolConfig
	if err := agentconfig.DecodeJSONFile("daemon.json", []byte(`{"type":"daemon-patrol-config","version":1,"patrols":{"scheduled_maintenance":{"enabled":true,"window":"03:00"}}}`), &cfg); err != nil {
		t.Fatalf("decoding a config that sets window: %v", err)
	}
	if keys := deprecatedMaintenanceKeys(&cfg); !slices.Contains(keys, "window") {
		t.Errorf("deprecatedMaintenanceKeys = %v, want window", keys)
	}
	if keys := deprecatedMaintenanceKeys(maintenanceWindowAt("")); slices.Contains(keys, "window") {
		t.Errorf("a config without window names it: %v", keys)
	}

	d, logs := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.sizes = map[string]gcMeasure{"hq": {631 * mib, 0}}
	f.quietUntil = 0 // the town is busy, so the reconciler's cycle defers
	d.patrolConfig = &cfg
	dueCycleTick(t, d)

	out := logs.String()
	if !strings.Contains(out, "do not start the cycle; the reconciler starts it when a duty is due") {
		t.Errorf("warning does not say the keys do not start the cycle:\n%s", out)
	}
	if strings.Contains(out, "window is still read") {
		t.Errorf("warning still says the window is read:\n%s", out)
	}
	if len(f.gcCalls) != 0 {
		t.Errorf("gc ran on a busy town: %v", f.gcCalls)
	}
}

// The retired-keys warning logs once per distinct key set on the plain tick.
func TestScheduledMaintenanceDeprecatedKeysLogOncePerKeySet(t *testing.T) {
	t.Parallel()
	d, logs := gcTestDaemon(t)
	withGCFakes(t, d)
	cfg := gcModeConfig()
	d.patrolConfig = cfg

	d.runScheduledMaintenance()
	d.runScheduledMaintenance()
	if n := strings.Count(logs.String(), "deprecated config"); n != 1 {
		t.Fatalf("two ticks with one retired key set logged the warning %d times, want once:\n%s", n, logs.String())
	}

	cfg.Patrols.ScheduledMaintenance.Mode = "flatten"
	d.runScheduledMaintenance()
	if n := strings.Count(logs.String(), "deprecated config"); n != 2 {
		t.Errorf("a changed key set logged the warning %d times total, want twice:\n%s", n, logs.String())
	}
}

func TestIsPatrolEnabledScheduledMaintenance(t *testing.T) {
	t.Parallel()
	// Nil config — disabled (opt-in)
	if IsPatrolEnabled(nil, "scheduled_maintenance") {
		t.Error("expected scheduled_maintenance disabled with nil config")
	}

	// Explicitly disabled
	config := &DaemonPatrolConfig{
		Patrols: &PatrolsConfig{
			ScheduledMaintenance: &ScheduledMaintenanceConfig{
				Enabled: false,
			},
		},
	}
	if IsPatrolEnabled(config, "scheduled_maintenance") {
		t.Error("expected scheduled_maintenance disabled when Enabled=false")
	}

	// Enabled
	config.Patrols.ScheduledMaintenance.Enabled = true
	if !IsPatrolEnabled(config, "scheduled_maintenance") {
		t.Error("expected scheduled_maintenance enabled when Enabled=true")
	}
}

// updateOnWindow is a 03:00 maintenance window with the update trigger on: the
// update job owns the nightly cycle.
func updateOnWindow(window string) *DaemonPatrolConfig {
	cfg := maintenanceWindowAt(window)
	cfg.Patrols.Update = &agentconfig.UpdateConfig{Enabled: true}
	return cfg
}

// TestMaintenanceWindowTickDefersWhenUpdateEnabled: a tick with no request
// starts no cycle with the update trigger on.
func TestMaintenanceWindowTickDefersWhenUpdateEnabled(t *testing.T) {
	t.Parallel()

	t.Run("no request starts no cycle", func(t *testing.T) {
		t.Parallel()
		d, f := requestDaemon(t, gcTestNow)
		d.patrolConfig = updateOnWindow("03:00")

		d.runScheduledMaintenance()

		if len(f.gcCalls) != 0 {
			t.Errorf("gc calls = %v with the update trigger on and no request, want none", f.gcCalls)
		}
		if d.maintenanceGCRunning.Load() {
			t.Error("the tick left a cycle running")
		}
	})
}

// TestScheduledMaintenanceTickStartsNoCycle: a tick with no request starts no
// cycle even inside the configured window. The reconciler starts the cycle
// when a duty is due; the tick's own work is the catch-ups (gt-usb54k). The
// daemon's clock reads inside its 03:00 window, where the old code started one.
func TestScheduledMaintenanceTickStartsNoCycle(t *testing.T) {
	t.Parallel()
	d, f := requestDaemon(t, gcTestNow)
	// Tonight's backup already on disk and a recent gc keep both catch-ups
	// silent, so the assertions below see only a cycle's work: none may start.
	if err := os.MkdirAll(doltbackup.PartialDir(f.backupRoot, gcTestNow), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := doltbackup.Commit(f.backupRoot, doltbackup.Manifest{Started: gcTestNow, Finished: gcTestNow, Databases: []string{"hq"}}); err != nil {
		t.Fatal(err)
	}

	d.runScheduledMaintenance()

	if len(f.backupCalls) != 0 {
		t.Errorf("backup calls = %v for a tick with no request inside the window, want none", f.backupCalls)
	}
	if len(f.gcCalls) != 0 {
		t.Errorf("gc calls = %v for a tick with no request inside the window, want none", f.gcCalls)
	}
	if d.maintenanceGCRunning.Load() {
		t.Error("the tick left a cycle running")
	}
}
