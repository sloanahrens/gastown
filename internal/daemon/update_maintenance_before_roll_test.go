package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/update"
)

// instantSleepClock is the rig's fake clock with a Sleep that advances it at
// once, so the step's ten-minute bound passes with no real wait.
type instantSleepClock struct{ *clockwork.FakeClock }

func (c instantSleepClock) Sleep(d time.Duration) { c.Advance(d) }

// newMaintenanceRollRig is the update Job rig with a live reconciler over the gc
// fakes and a backup that is due, so the roll is due with a cycle to start.
func newMaintenanceRollRig(t *testing.T) *updateJobRig {
	t.Helper()
	r := newUpdateJobRig(t, &config.UpdateConfig{Enabled: true, Window: "03:00"})
	live := false
	r.d.patrolConfig.Patrols.Reconciler = &config.ReconcilerConfig{Enabled: true, Shadow: &live}
	f := withGCFakes(t, r.d)
	f.sizes, f.serverDBs = map[string]gcMeasure{"hq": {mib, mib}}, []string{"hq"}
	r.d.clock = instantSleepClock{r.clock}
	r.pairFor(t, r.commits[2], true, true)
	return r
}

// TestDaemonMaintenanceBeforeRoll: a due duty starts the maintenance cycle
// before the Job is launched; every other outcome is logged, kept for the
// attention item, and the Job still launches.
func TestDaemonMaintenanceBeforeRoll(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		setup     func(d *Daemon)
		want      string
		wantStart bool
	}{
		{name: "a due duty runs the cycle before the Job", want: update.MaintenanceDone, wantStart: true},
		{name: "a cycle still running at the bound times out", want: update.MaintenanceTimedOut, wantStart: true,
			setup: func(d *Daemon) { d.maint.dispatch = func(func()) {} }},
		{name: "an unreadable duty fails", want: update.MaintenanceFailed, setup: func(d *Daemon) {
			d.maint.backupRoot = func() (string, error) { return "", errors.New("backup root unreadable") }
		}},
		{name: "a cycle already running defers", want: update.MaintenanceDeferred,
			setup: func(d *Daemon) { d.maintenanceGCRunning.Store(true) }},
		{name: "a shadow patrol starts nothing", want: update.MaintenanceDone,
			setup: func(d *Daemon) { shadow := true; d.patrolConfig.Patrols.Reconciler.Shadow = &shadow }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newMaintenanceRollRig(t)
			if tt.setup != nil {
				tt.setup(r.d)
			}
			r.d.triggerUpdate()

			outcome, ok := r.d.lastRollMaintenance()
			if !ok || outcome.Outcome != tt.want {
				t.Errorf("kept outcome = %q (set %v), want %q", outcome.Outcome, ok, tt.want)
			}
			logs := r.logs.String()
			if !strings.Contains(logs, "update: maintenance before the roll: "+tt.want) {
				t.Errorf("log does not hold the %q outcome line:\n%s", tt.want, logs)
			}
			if name := "gt-update-" + r.commits[2][:12]; len(r.cluster.calls) != 1 || r.cluster.calls[0] != name {
				t.Errorf("Jobs created = %q, want %q after the %q outcome", r.cluster.calls, name, tt.want)
			}
			if started := strings.Index(logs, "started the maintenance cycle"); (started >= 0) != tt.wantStart ||
				tt.wantStart && started > strings.Index(logs, "created Job") {
				t.Errorf("maintenance started = %v, want %v, before the Job", started >= 0, tt.wantStart)
			}
		})
	}
}
