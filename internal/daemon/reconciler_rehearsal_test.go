package daemon

import (
	"bytes"
	"log"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// TestReconcilerObservesOnlyInARehearsal: a rehearsal daemon (SkipBuildCheckout)
// only observes, whatever its block's shadow says; a daemon without the marker
// reads shadow false as live. Removing the marker check turns the first row red.
func TestReconcilerObservesOnlyInARehearsal(t *testing.T) {
	t.Parallel()
	live := false
	due := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}
	for _, tt := range []struct {
		name       string
		rehearsal  bool
		wantShadow bool
		wantPass   string
		wantDuties []string
	}{
		{"a rehearsal with shadow false", true, true, "reconciler: pass (shadow)", nil},
		{"not a rehearsal", false, false, "reconciler: pass (live)", []string{config.ReconcilerDutyBackup}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			d := &Daemon{config: &Config{TownRoot: t.TempDir(), SkipBuildCheckout: tt.rehearsal}, logger: log.New(&logs, "", 0),
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{Reconciler: &config.ReconcilerConfig{Enabled: true, Shadow: &live}}},
				maint: maintenanceSeams{serverDatabases: func(*Daemon) ([]string, error) { return nil, nil },
					backupRoot: func() (string, error) { return t.TempDir(), nil }}}
			stubPassSeams(t, d, 0)
			d.runReconciler()
			shadow := d.reconcilerShadow()
			duties := d.reconcilerCyclePlan(d.clk().Now(), due).Duties
			if shadow != tt.wantShadow || !slices.Equal(duties, tt.wantDuties) || !strings.HasPrefix(strings.TrimSpace(logs.String()), tt.wantPass) {
				t.Fatalf("rehearsal=%v: shadow=%v, duties=%q, log=%q; want %v, %q, %q", tt.rehearsal, shadow, duties, logs.String(), tt.wantShadow, tt.wantDuties, tt.wantPass)
			}
		})
	}
}
