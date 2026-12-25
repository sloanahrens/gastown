package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/update"
)

// instantSleepClock is the rig's fake clock with a Sleep that advances it at once
// and counts the sleeps, so a test asserts the pre-roll step never sleeps.
type instantSleepClock struct {
	*clockwork.FakeClock
	sleeps *int
}

func (c instantSleepClock) Sleep(d time.Duration) {
	*c.sleeps = *c.sleeps + 1
	c.Advance(d)
}

// maintenanceRollRig watches the cycle the pre-roll step starts: cycles counts
// dispatches and jobsAtCycleStart is the update Jobs the cluster held at the
// first one (-1 = none), so ordering is observed state, not another
// component's log text, and notifier answers the step's alert in-process.
type maintenanceRollRig struct {
	*updateJobRig
	cycles           int
	jobsAtCycleStart int
	sleeps           int
	holdCycle        bool // dispatch the cycle without running it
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
	r.d.clock = instantSleepClock{FakeClock: r.clock, sleeps: &r.sleeps}
	r.d.maint.dispatch = func(fn func()) {
		r.cycles++
		if r.jobsAtCycleStart < 0 {
			r.jobsAtCycleStart = len(r.cluster.calls)
		}
		if !r.holdCycle {
			fn()
		}
	}
	r.pairFor(t, r.commits[2], true, true)
	return r
}

// parkDueDuties writes the duty record a pass would write, then parks every
// duty in it, so the pre-roll Start carries the parks forward and no due duty
// may start a cycle.
func parkDueDuties(t *testing.T, r *maintenanceRollRig) {
	t.Helper()
	now := r.d.clk().Now()
	obs := r.d.observeDuties(r.d.ctx, now)
	if err := WriteDutyState(r.d.config.TownRoot, now, obs, nil); err != nil {
		t.Fatalf("seed the duty record: %v", err)
	}
	for _, o := range obs {
		if err := ParkDuty(r.d.config.TownRoot, o.Duty, now.Add(-time.Hour), "it failed"); err != nil {
			t.Fatalf("park %s: %v", o.Duty, err)
		}
	}
}

// TestDaemonMaintenanceBeforeRoll: a due duty starts the maintenance cycle
// before the Job is launched; every outcome is logged, kept for the attention
// item, and the Job still launches.
func TestDaemonMaintenanceBeforeRoll(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		setup      func(t *testing.T, r *maintenanceRollRig)
		want       string
		wantDetail string
		wantStart  bool
		wantAlert  bool
		wantRecord bool
		wantHold   bool // the held flag stops the roll before the step runs
		wantWait   bool // the started cycle stays running: the roll waits for a later check
	}{
		{name: "no duty record: Start writes it and runs the cycle", want: update.MaintenanceDone, wantStart: true, wantAlert: true, wantRecord: true},
		{name: "a cycle that stays running waits for a later check", wantStart: true, wantWait: true,
			setup: func(_ *testing.T, r *maintenanceRollRig) { r.holdCycle = true }},
		{name: "an unreadable backup root fails", want: update.MaintenanceFailed, setup: func(_ *testing.T, r *maintenanceRollRig) {
			r.d.maint.backupRoot = func() (string, error) { return "", errors.New("backup root unreadable") }
		}},
		{name: "an unreadable database listing fails naming the duty", want: update.MaintenanceFailed, wantDetail: "duty: ",
			setup: func(_ *testing.T, r *maintenanceRollRig) {
				r.d.maint.serverDatabases = func(*Daemon) ([]string, error) {
					return nil, errors.New("server databases unreadable")
				}
			}},
		{name: "a cycle already running holds the roll before the step runs", wantHold: true,
			setup: func(_ *testing.T, r *maintenanceRollRig) { r.d.maintenanceGCRunning.Store(true) }},
		{name: "a parked due duty starts nothing and defers", want: update.MaintenanceDeferred,
			setup: func(t *testing.T, r *maintenanceRollRig) { parkDueDuties(t, r) }},
		{name: "a shadow patrol is not live and starts nothing", want: update.MaintenanceDone, wantDetail: "not live",
			setup: func(_ *testing.T, r *maintenanceRollRig) {
				shadow := true
				r.d.patrolConfig.Patrols.Reconciler.Shadow = &shadow
			}},
		{name: "a disabled patrol is not live and starts nothing", want: update.MaintenanceDone,
			setup: func(_ *testing.T, r *maintenanceRollRig) { r.d.disabledPatrols = map[string]bool{"reconciler": true} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newMaintenanceRollRig(t)
			if tt.setup != nil {
				tt.setup(t, r)
			}
			r.d.triggerUpdate()

			if tt.wantHold {
				if _, err := os.Stat(filepath.Join(update.Dir(r.d.config.TownRoot), rollMaintenanceFile)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("maintenance record: stat error = %v, want no record file written", err)
				}
				if len(r.cluster.calls) != 0 {
					t.Errorf("Jobs created = %q, want none while the flag is held", r.cluster.calls)
				}
				if r.cycles != 0 {
					t.Errorf("maintenance cycles dispatched = %d, want none while the flag is held", r.cycles)
				}
				if logs := r.logs.String(); !strings.Contains(logs, "the maintenance flag is held") {
					t.Errorf("log does not hold the flag-held line:\n%s", logs)
				}
				return
			}
			if tt.wantWait {
				if len(r.cluster.calls) != 0 {
					t.Errorf("Jobs created = %q, want none while the cycle runs", r.cluster.calls)
				}
				if r.cycles != 1 {
					t.Errorf("maintenance cycles dispatched = %d, want 1", r.cycles)
				}
				if _, err := os.Stat(filepath.Join(update.Dir(r.d.config.TownRoot), rollMaintenanceFile)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("maintenance record: stat error = %v, want no record while the cycle runs", err)
				}
				if logs := r.logs.String(); !strings.Contains(logs, "update: maintenance before the roll: started; the roll waits for the next check") {
					t.Errorf("log does not hold the wait line:\n%s", logs)
				}
				return
			}

			rec, _ := readRollMaintenance(t, r.d.config.TownRoot)
			if rec.Outcome != tt.want {
				t.Errorf("recorded outcome = %q, want %q", rec.Outcome, tt.want)
			}
			if tt.wantDetail != "" && !strings.Contains(rec.Detail, tt.wantDetail) {
				t.Errorf("recorded outcome detail = %q, want it to contain %q", rec.Detail, tt.wantDetail)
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
			if tt.wantRecord {
				state, err := ReadDutyState(r.d.config.TownRoot)
				if err != nil {
					t.Errorf("read the duty record Start wrote: %v", err)
				} else if state.find(config.ReconcilerDutyBackup) == nil {
					t.Errorf("duty record names %+v, want the backup duty Start judged due", state.Duties)
				}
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

// TestPodUpdateDoesNotWaitForMaintenance: a cycle that stays running returns the
// heartbeat at once with no Job created and no sleep on the clock (gt-k6n3iv).
func TestPodUpdateDoesNotWaitForMaintenance(t *testing.T) {
	t.Parallel()
	r := newMaintenanceRollRig(t)
	r.holdCycle = true
	r.d.triggerUpdate()
	r.d.triggerUpdate()
	if len(r.cluster.calls) != 0 {
		t.Errorf("Jobs created = %q, want none while the maintenance cycle runs", r.cluster.calls)
	}
	if r.sleeps != 0 {
		t.Errorf("clock slept %d time(s), want no sleep while the maintenance cycle runs", r.sleeps)
	}
	if r.cycles != 1 {
		t.Errorf("maintenance cycles dispatched = %d, want 1", r.cycles)
	}
	if n := strings.Count(r.logs.String(), "update: maintenance before the roll: started"); n != 1 {
		t.Errorf("wait line logged %d time(s) over two checks, want 1 (the check that started the cycle)", n)
	}
}

// TestPodUpdateLaunchesAfterMaintenance: once the started cycle ends, the next
// check launches the Job and starts no second cycle even with the duty still due
// (gt-k6n3iv).
func TestPodUpdateLaunchesAfterMaintenance(t *testing.T) {
	t.Parallel()
	r := newMaintenanceRollRig(t)
	r.holdCycle = true
	r.d.triggerUpdate()
	if len(r.cluster.calls) != 0 {
		t.Fatalf("Jobs created = %q, want none while the maintenance cycle runs", r.cluster.calls)
	}
	r.d.maintenanceGCRunning.Store(false) // the cycle's cleanup releases the flag
	r.d.triggerUpdate()
	name := "gt-update-" + r.commits[2][:12]
	if len(r.cluster.calls) != 1 || r.cluster.calls[0] != name {
		t.Errorf("Jobs created = %q, want %q on the check after the cycle ended", r.cluster.calls, name)
	}
	if r.cycles != 1 {
		t.Errorf("maintenance cycles dispatched = %d, want 1: a duty still due must not start a second cycle", r.cycles)
	}
}

func readRollMaintenance(t *testing.T, town string) (rollMaintenanceRecord, os.FileMode) {
	info, serr := os.Stat(filepath.Join(update.Dir(town), rollMaintenanceFile))
	data, rerr := os.ReadFile(filepath.Join(update.Dir(town), rollMaintenanceFile))
	var rec rollMaintenanceRecord
	if err := errors.Join(serr, rerr, json.Unmarshal(data, &rec)); err != nil {
		t.Fatal(err)
	}
	return rec, info.Mode().Perm()
}

// TestMaintenanceBeforeRollRecordsEachOutcome: each outcome lands with its detail, the clock's time and mode 0600.
func TestMaintenanceBeforeRollRecordsEachOutcome(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, want string
		setup      func(*maintenanceRollRig)
	}{
		{"done", update.MaintenanceDone, func(*maintenanceRollRig) {}},
		{"deferred", update.MaintenanceDeferred, func(r *maintenanceRollRig) { r.d.maintenanceGCRunning.Store(true) }},
		{"failed", update.MaintenanceFailed, func(r *maintenanceRollRig) {
			r.d.maint.backupRoot = func() (string, error) { return "", errors.New("unreadable") }
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newMaintenanceRollRig(t)
			tt.setup(r)
			out, _ := r.d.maintenanceBeforeRoll(r.d.ctx)
			rec, mode := readRollMaintenance(t, r.d.config.TownRoot)
			if out.Outcome != tt.want || rec.Outcome != tt.want || rec.Detail != out.Detail || !rec.At.Equal(r.d.clk().Now()) || mode != 0o600 {
				t.Errorf("record = %q %q at %v mode %v, want %q %q at the clock's %v mode 0600", rec.Outcome, rec.Detail, rec.At, mode, tt.want, out.Detail, r.d.clk().Now())
			}
		})
	}
}

// TestMaintenanceBeforeRollWriteFailureIsLogged: the update directory is a file, so the record cannot be written; it is logged and the outcome still returned.
func TestMaintenanceBeforeRollWriteFailureIsLogged(t *testing.T) {
	t.Parallel()
	r := newMaintenanceRollRig(t)
	if err := errors.Join(os.MkdirAll(filepath.Dir(update.Dir(r.d.config.TownRoot)), 0o755), os.WriteFile(update.Dir(r.d.config.TownRoot), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	out, _ := r.d.maintenanceBeforeRoll(r.d.ctx)
	if out.Outcome != update.MaintenanceDone || !strings.Contains(r.logs.String(), "update: maintenance outcome not recorded: ") {
		t.Errorf("outcome %q, log:\n%s", out.Outcome, r.logs.String())
	}
}

// TestMaintenanceBeforeRollWriteFailureStillRaisesTheItem: when the record
// cannot be written, the outcome this daemon ran is kept in memory and the
// attention collector raises it; a stale record on disk is not raised in its
// place (gt-3y4ete).
func TestMaintenanceBeforeRollWriteFailureStillRaisesTheItem(t *testing.T) {
	t.Parallel()
	unreadable := func() (string, error) { return "", errors.New("unreadable") }
	collect := func(t *testing.T, r *maintenanceRollRig) ([]attention.Item, error) {
		t.Helper()
		return collectorFor(t, &attentionSources{d: r.d}, attention.KindUpdateMaintenance).collect(context.Background())
	}
	t.Run("the update directory is a file", func(t *testing.T) {
		t.Parallel()
		r := newMaintenanceRollRig(t)
		r.d.maint.backupRoot = unreadable
		if err := errors.Join(os.MkdirAll(filepath.Dir(update.Dir(r.d.config.TownRoot)), 0o755), os.WriteFile(update.Dir(r.d.config.TownRoot), nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		if out, _ := r.d.maintenanceBeforeRoll(r.d.ctx); out.Outcome != update.MaintenanceFailed {
			t.Fatalf("outcome = %q, want %q", out.Outcome, update.MaintenanceFailed)
		}
		items, err := collect(t, r)
		if err != nil || len(items) != 1 || items[0].Key != "update-maintenance:"+update.MaintenanceFailed {
			t.Fatalf("collect = %+v, %v; want the failed item kept in memory", items, err)
		}
		r.d.rollMaintMu.Lock()
		r.d.rollMaint, r.d.rollMaintSet = update.MaintenanceOutcome{Outcome: update.MaintenanceDone}, true
		r.d.rollMaintMu.Unlock()
		if items, err := collect(t, r); err != nil || len(items) != 0 {
			t.Fatalf("collect on a done outcome in memory = %+v, %v; want no items and no error", items, err)
		}
	})
	t.Run("a stale record is not raised in its place", func(t *testing.T) {
		t.Parallel()
		r := newMaintenanceRollRig(t)
		root := r.d.config.TownRoot
		writeUpdateMaintenanceRecord(t, root, rollMaintenanceRecord{Outcome: update.MaintenanceDeferred, Detail: "stale", At: r.d.clk().Now()})
		dir := update.Dir(root)
		//testpolicy:allow no-exec-files — the target is the fixture directory: a read-only dir needs its search bit
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		//testpolicy:allow no-exec-files — the target is the fixture directory: restores its write bit for t.TempDir cleanup
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		r.d.maint.backupRoot = unreadable
		if out, _ := r.d.maintenanceBeforeRoll(r.d.ctx); out.Outcome != update.MaintenanceFailed {
			t.Fatalf("outcome = %q, want %q", out.Outcome, update.MaintenanceFailed)
		}
		if !strings.Contains(r.logs.String(), "update: maintenance outcome not recorded: ") {
			t.Fatalf("log does not hold the failed record write:\n%s", r.logs.String())
		}
		items, err := collect(t, r)
		if err != nil || len(items) != 1 || items[0].Key != "update-maintenance:"+update.MaintenanceFailed {
			t.Fatalf("collect = %+v, %v; want the in-memory failed item, not the stale deferred record", items, err)
		}
	})
}

// TestMaintenanceBeforeRollOverwritesTheRecord: a second run replaces the first run's record whole.
func TestMaintenanceBeforeRollOverwritesTheRecord(t *testing.T) {
	t.Parallel()
	r := newMaintenanceRollRig(t)
	r.d.maintenanceGCRunning.Store(true)
	first, _ := r.d.maintenanceBeforeRoll(r.d.ctx)
	r.d.maintenanceGCRunning.Store(false)
	second, _ := r.d.maintenanceBeforeRoll(r.d.ctx)
	rec, _ := readRollMaintenance(t, r.d.config.TownRoot)
	if first.Outcome == second.Outcome || rec.Outcome != second.Outcome || rec.Detail != second.Detail {
		t.Errorf("first %q, second %q, record %q %q: want the record to hold the second run whole", first.Outcome, second.Outcome, rec.Outcome, rec.Detail)
	}
}
