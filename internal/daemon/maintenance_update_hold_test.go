package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// TestMaintenanceHoldsForAnUpdateJob covers updateRunHold's rows, then a due duty
// that waits for an active Job: no cycle starts and the flag stays free, and the
// duty starts once the Job is gone.
func TestMaintenanceHoldsForAnUpdateJob(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		client  updateJobClient
		want    string // the hold's reason, or "" for none
		wantLog string // a substring the log carries; "" means no line at all
	}{
		{name: "a nil cluster client holds nothing", client: nil},
		{name: "no Job holds nothing", client: &fakeUpdateJob{}},
		{name: "an active Job holds and names it", client: &fakeUpdateJob{active: []string{"gt-update-abc"}},
			want: "update Job gt-update-abc is still active; not starting a maintenance cycle"},
		{name: "a failed read holds nothing and is logged", client: &fakeUpdateJob{listErr: errors.New("list refused")},
			wantLog: "the update Jobs cannot be read: list refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, logs := gcTestDaemon(t)
			d.updateJob = tt.client
			if got := d.updateRunHold(gcTestNow); got != tt.want {
				t.Errorf("updateRunHold() = %q, want %q", got, tt.want)
			}
			if got := logs.String(); !strings.Contains(got, tt.wantLog) || (tt.wantLog == "" && got != "") {
				t.Errorf("log = %q, want it to carry %q and nothing else", got, tt.wantLog)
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
}
