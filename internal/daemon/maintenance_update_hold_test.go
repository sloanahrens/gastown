package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/reconcile"
	"github.com/steveyegge/gastown/internal/update"
)

// TestMaintenanceHoldsForAnUpdateJob covers updateRunHold's rows and its outage limit,
// a due duty that waits for an active Job and starts after it, and the pre-roll
// start deferring on the same hold.
func TestMaintenanceHoldsForAnUpdateJob(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		client updateJobClient
		want   string // the hold's reason, or "" for none
	}{
		{name: "a nil cluster client holds nothing", client: nil},
		{name: "no Job holds nothing", client: &fakeUpdateJob{}},
		{name: "an active Job holds and names it", client: &fakeUpdateJob{active: []string{"gt-update-abc"}},
			want: "update Job gt-update-abc is still active; not starting a maintenance cycle"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, logs := gcTestDaemon(t)
			d.updateJob = tt.client
			if got := d.updateRunHold(gcTestNow); got != tt.want {
				t.Errorf("updateRunHold() = %q, want %q", got, tt.want)
			}
			if got := logs.String(); got != "" {
				t.Errorf("log = %q, want no line", got)
			}
		})
	}

	// A failed read holds with its error until updateReadHoldLimit after the
	// outage's first failure; a good read restarts it, a gap over the limit a new outage.
	failing := errors.New("list refused")
	type read struct {
		at   time.Duration
		err  error // nil for a good read
		held bool
	}
	outages := []struct {
		name   string
		reads  []read
		logged int
	}{ // logged: past-the-limit announcements
		{name: "a failed read at 0 holds", reads: []read{{0, failing, true}}},
		{name: "a failed read at 29 minutes holds", reads: []read{{0, failing, true}, {29 * time.Minute, failing, true}}},
		{name: "a failed read at 30 minutes holds nothing", logged: 1, reads: []read{{0, failing, true}, {15 * time.Minute, failing, true}, {30 * time.Minute, failing, false}}},
		{name: "a good read restarts the 30 minutes", logged: 1, reads: []read{{0, failing, true}, {20 * time.Minute, nil, false}, {40 * time.Minute, failing, true}, {70 * time.Minute, failing, false}}},
		{name: "a failure at 0 then the next at 60 minutes holds", reads: []read{{0, failing, true}, {60 * time.Minute, failing, true}}},
	}
	for _, tt := range outages {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, logs := gcTestDaemon(t)
			job := &fakeUpdateJob{}
			d.updateJob = job
			for _, r := range tt.reads {
				job.listErr = r.err
				got := d.updateRunHold(gcTestNow.Add(r.at))
				if (got != "") != r.held || (r.held && !strings.Contains(got, failing.Error())) {
					t.Fatalf("at %s updateRunHold() = %q, want held=%v with the read error", r.at, got, r.held)
				}
			}
			if n := strings.Count(logs.String(), "have been unreadable"); n != tt.logged {
				t.Errorf("announcements = %d, want %d; log:\n%s", n, tt.logged, logs.String())
			}
		})
	}

	t.Run("a due duty waits for the Job and starts after it", func(t *testing.T) {
		t.Parallel()
		d, f, logs, _ := reconcilerStartDaemon(t, nil)
		seedDutyRecord(t, d.config.TownRoot, gcTestNow)
		f.sizes = map[string]gcMeasure{"hq": {mib, mib}, "gastown": {mib, mib}}
		f.serverDBs = []string{"gastown", "hq"}
		d.maint.gcExternal = func(*Daemon) (bool, string) { return false, "stub" }
		job := &fakeUpdateJob{active: []string{"gt-update-abc"}}
		d.updateJob = job
		obs := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}
		job.listErr = errors.New("list refused")
		for tick := 0; tick < 2; tick++ {
			if d.reconcilerStartCycle(gcTestNow, obs) || d.maintenanceGCRunning.Load() {
				t.Fatalf("tick %d with an unreadable Job list: a cycle started or the flag is held; want neither", tick)
			}
		}
		const unread = "scheduled_maintenance: the update Jobs cannot be read: list refused; not starting a maintenance cycle"
		if n := strings.Count(logs.String(), unread); n != 1 {
			t.Errorf("failed-read hold lines = %d, want 1 over two ticks; log:\n%s", n, logs.String())
		}
		job.listErr = nil
		if d.reconcilerStartCycle(gcTestNow, obs) || d.maintenanceGCRunning.Load() {
			t.Fatal("with an update Job active a cycle started or the flag is held; want neither")
		}
		job.active = nil
		if !d.reconcilerStartCycle(gcTestNow, obs) {
			t.Fatal("reconcilerStartCycle() = false once the Job is gone, want the duty started")
		}
		if !strings.Contains(logs.String(), "scheduled_maintenance: update Job gt-update-abc is still active") {
			t.Errorf("log names no hold; log:\n%s", logs.String())
		}
	})

	t.Run("the pre-roll start defers while a Job is active and the flag stays free", func(t *testing.T) {
		t.Parallel()
		d, f, _, _ := reconcilerStartDaemon(t, nil)
		d.clock = clockwork.NewFakeClockAt(gcTestNow)
		seedDutyRecord(t, d.config.TownRoot, gcTestNow)
		f.sizes = map[string]gcMeasure{"hq": {mib, mib}, "gastown": {mib, mib}}
		f.serverDBs = []string{"gastown", "hq"}
		d.maint.gcExternal = func(*Daemon) (bool, string) { return false, "stub" }
		d.updateJob = &fakeUpdateJob{active: []string{"gt-update-abc"}}
		obs := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}
		roll := &rollMaintenance{d: d, obs: obs}
		if err := roll.Start(context.Background()); !errors.Is(err, update.ErrMaintenanceDeferred) {
			t.Fatalf("rollMaintenance.Start() = %v, want update.ErrMaintenanceDeferred", err)
		}
		if d.maintenanceGCRunning.Load() {
			t.Error("the maintenance flag is held with an update Job active; want it free")
		}
	})
}
