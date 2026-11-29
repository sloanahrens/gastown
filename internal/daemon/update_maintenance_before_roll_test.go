package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/update"
)

// instantSleepClock is the rig's fake clock with a Sleep that advances it at
// once, so the step's ten-minute bound passes with no real wait.
type instantSleepClock struct{ *clockwork.FakeClock }

func (c instantSleepClock) Sleep(d time.Duration) { c.Advance(d) }

// maintenanceRollRig watches the cycle the pre-roll step starts: cycles counts
// dispatches and jobsAtCycleStart is the update Jobs the cluster held at the
// first one (-1 = none), so ordering is observed state, not another
// component's log text, and notifier answers the step's alert in-process.
type maintenanceRollRig struct {
	*updateJobRig
	cycles           int
	jobsAtCycleStart int
	holdCycle        bool // dispatch the cycle without running it, for the timeout
	notifier         *notifyfake.Recorder
}

// newMaintenanceRollRig is the update Job rig with a live reconciler over the gc
// fakes and a backup that is due, so the roll is due with a cycle to start.
func newMaintenanceRollRig(t *testing.T) *maintenanceRollRig {
	t.Helper()
	r := &maintenanceRollRig{
		updateJobRig:     newUpdateJobRig(t, &config.UpdateConfig{Enabled: true, Window: "03:00"}),
		jobsAtCycleStart: -1,
	}
	live := false
	r.d.patrolConfig.Patrols.Reconciler = &config.ReconcilerConfig{Enabled: true, Shadow: &live}
	// The cycle's town-state step alerts when no scheduled_maintenance config
	// names a root; answer it in-process instead of execing gt escalate.
	r.notifier = notifyfake.New()
	r.d.notifier = r.notifier
	// production passes the daemon's context; this one is set the same way.
	r.d.ctx = context.Background()
	f := withGCFakes(t, r.d)
	f.sizes, f.serverDBs = map[string]gcMeasure{"hq": {mib, mib}}, []string{"hq"}
	r.d.clock = instantSleepClock{r.clock}
	r.d.maint.dispatch = func(fn func()) {
		r.cycles++
		if r.jobsAtCycleStart < 0 {
			r.jobsAtCycleStart = len(r.cluster.calls)
		}
		if !r.holdCycle {
			fn()
		}
	}
	// The reconciler pass writes the duty record before it starts a cycle, and
	// the pre-roll step reads it, so the fixture holds the duties it judges due.
	now := r.d.clk().Now()
	if err := WriteDutyState(r.d.config.TownRoot, now, r.d.observeDuties(r.d.ctx, now), nil); err != nil {
		t.Fatalf("seed the duty record: %v", err)
	}
	r.pairFor(t, r.commits[2], true, true)
	return r
}

// TestDaemonMaintenanceBeforeRoll: a due duty starts the maintenance cycle
// before the Job is launched; every outcome is logged, kept for the attention
// item, and the Job still launches.
func TestDaemonMaintenanceBeforeRoll(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		setup      func(r *maintenanceRollRig)
		want       string
		wantDetail string
		wantStart  bool
		wantAlert  bool
	}{
		{name: "a due duty runs the cycle before the Job", want: update.MaintenanceDone, wantStart: true, wantAlert: true},
		{name: "a cycle still running at the bound times out", want: update.MaintenanceTimedOut, wantStart: true,
			setup: func(r *maintenanceRollRig) { r.holdCycle = true }},
		{name: "an unreadable backup root fails", want: update.MaintenanceFailed, setup: func(r *maintenanceRollRig) {
			r.d.maint.backupRoot = func() (string, error) { return "", errors.New("backup root unreadable") }
		}},
		{name: "an unreadable database listing fails naming the duty", want: update.MaintenanceFailed, wantDetail: "duty: ",
			setup: func(r *maintenanceRollRig) {
				r.d.maint.serverDatabases = func(*Daemon) ([]string, error) {
					return nil, errors.New("server databases unreadable")
				}
			}},
		{name: "a cycle already running declines the start and defers", want: update.MaintenanceDeferred,
			setup: func(r *maintenanceRollRig) { r.d.maintenanceGCRunning.Store(true) }},
		{name: "a shadow patrol is not live and starts nothing", want: update.MaintenanceDone, wantDetail: "not live",
			setup: func(r *maintenanceRollRig) { shadow := true; r.d.patrolConfig.Patrols.Reconciler.Shadow = &shadow }},
		{name: "a disabled patrol is not live and starts nothing", want: update.MaintenanceDone,
			setup: func(r *maintenanceRollRig) { r.d.disabledPatrols = map[string]bool{"reconciler": true} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newMaintenanceRollRig(t)
			if tt.setup != nil {
				tt.setup(r)
			}
			r.d.triggerUpdate()

			outcome, ok := r.d.lastRollMaintenance()
			if !ok || outcome.Outcome != tt.want {
				t.Errorf("kept outcome = %q (set %v), want %q", outcome.Outcome, ok, tt.want)
			}
			if tt.wantDetail != "" && !strings.Contains(outcome.Detail, tt.wantDetail) {
				t.Errorf("kept outcome detail = %q, want it to contain %q", outcome.Detail, tt.wantDetail)
			}
			if logs := r.logs.String(); !strings.Contains(logs, "update: maintenance before the roll: "+tt.want) {
				t.Errorf("log does not hold the %q outcome line:\n%s", tt.want, logs)
			}
			if name := "gt-update-" + r.commits[2][:12]; len(r.cluster.calls) != 1 || r.cluster.calls[0] != name {
				t.Errorf("Jobs created = %q, want %q after the %q outcome", r.cluster.calls, name, tt.want)
			}
			if started := r.cycles > 0; started != tt.wantStart {
				t.Errorf("maintenance cycles dispatched = %d, want started = %v", r.cycles, tt.wantStart)
			}
			if tt.wantStart && r.jobsAtCycleStart != 0 {
				t.Errorf("cycle dispatched with %d update Job(s) already created, want 0", r.jobsAtCycleStart)
			}
			// Only a cycle that runs reaches the town-state step's alert; every
			// row that runs none must stay silent.
			var fps []string
			for _, c := range r.notifier.Escalations() {
				fps = append(fps, c.Escalation.Fingerprint)
			}
			if tt.wantAlert {
				if !slices.Contains(fps, alertKeyTownStateNightly) {
					t.Errorf("escalation fingerprints = %q, want one %q", fps, alertKeyTownStateNightly)
				}
			} else if len(fps) != 0 {
				t.Errorf("escalation fingerprints = %q, want none", fps)
			}
		})
	}
}
