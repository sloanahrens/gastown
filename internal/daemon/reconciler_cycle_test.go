package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/estop"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// TestReconcilerCycleWanted covers which due duties a maintenance cycle may
// start for: a live patrol names them, while a shadow patrol and a set running
// flag each answer nothing, a standby reason names no gc duty, and the
// town_state duty is left out when its root cannot be read.
func TestReconcilerCycleWanted(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	live := false
	overdueBackup := []reconcile.Observation{
		{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue},
	}
	overdueGC := []reconcile.Observation{
		{Duty: config.ReconcilerDutyGC + ":hq", Verdict: reconcile.VerdictOverdue},
	}
	overdueTownState := []reconcile.Observation{
		{Duty: config.ReconcilerDutyTownState, Verdict: reconcile.VerdictOverdue},
	}

	// liveDaemon builds a daemon on a fresh town whose reconciler block runs
	// live (shadow false), which a row changes when it needs another mode.
	liveDaemon := func(t *testing.T) *Daemon {
		t.Helper()
		return &Daemon{
			config: &Config{TownRoot: t.TempDir()},
			logger: log.New(io.Discard, "", 0),
			patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
				Reconciler: &config.ReconcilerConfig{Enabled: true, Shadow: &live},
			}},
		}
	}

	tests := []struct {
		name  string
		setup func(t *testing.T, d *Daemon)
		obs   []reconcile.Observation
		want  []string
	}{
		{"a live patrol with an overdue backup names it", nil, overdueBackup, []string{config.ReconcilerDutyBackup}},
		{"a shadow patrol names nothing", func(t *testing.T, d *Daemon) {
			// An unset shadow key is the shipped default, and reads shadow.
			d.patrolConfig.Patrols.Reconciler = &config.ReconcilerConfig{Enabled: true}
		}, overdueBackup, nil},
		{"a town ESTOP names no gc duty", func(t *testing.T, d *Daemon) {
			if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
				t.Fatal(err)
			}
		}, overdueGC, nil},
		{"a set running flag names nothing", func(t *testing.T, d *Daemon) {
			d.maintenanceGCRunning.Store(true)
		}, overdueBackup, nil},
		{"a live town_state with a readable root is named", func(t *testing.T, d *Daemon) {
			root := filepath.Join(t.TempDir(), "town-state")
			d.patrolConfig.Patrols.ScheduledMaintenance = &ScheduledMaintenanceConfig{
				TownStateBackupRoot: &root,
			}
		}, overdueTownState, []string{config.ReconcilerDutyTownState}},
		{"a town_state with no root is left out", nil, overdueTownState, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := liveDaemon(t)
			if tt.setup != nil {
				tt.setup(t, d)
			}
			if got := d.reconcilerCycleWanted(now, tt.obs); !slices.Equal(got, tt.want) {
				t.Errorf("reconcilerCycleWanted() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestReconcilerCycleList covers the databases a due-duty cycle runs over: a
// local answer lists through the data-dir lister and returns localDataDir true,
// an external answer through the server lister and returns false, and a failed
// or empty list is an error in both cases.
func TestReconcilerCycleList(t *testing.T) {
	t.Parallel()
	listErr := errors.New("the lister failed")
	tests := []struct {
		name         string
		external     bool
		local        []string
		localErr     error
		server       []string
		serverErr    error
		want         []string
		wantLocalDir bool
		wantErr      bool
		wantWrap     error
	}{
		{name: "a local answer lists the data dir", external: false, local: []string{"hq", "gastown"}, server: []string{"remote"},
			want: []string{"hq", "gastown"}, wantLocalDir: true},
		{name: "an external answer lists the server", external: true, local: []string{"local"}, server: []string{"hq"},
			want: []string{"hq"}, wantLocalDir: false},
		{name: "a local list failure is wrapped", external: false, localErr: listErr, wantErr: true, wantWrap: listErr, wantLocalDir: true},
		{name: "a local empty list is an error", external: false, local: nil, wantErr: true, wantLocalDir: true},
		{name: "an external list failure is wrapped", external: true, serverErr: listErr, wantErr: true, wantWrap: listErr},
		{name: "an external empty list is an error", external: true, server: nil, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{
				config: &Config{TownRoot: t.TempDir()},
				maint: maintenanceSeams{
					gcExternal:      func(*Daemon) (bool, string) { return tt.external, "stub" },
					gcDatabases:     func(string) ([]string, error) { return tt.local, tt.localErr },
					serverDatabases: func(*Daemon) ([]string, error) { return tt.server, tt.serverErr },
				},
			}
			got, localDir, err := d.reconcilerCycleList()
			if (err != nil) != tt.wantErr {
				t.Fatalf("reconcilerCycleList() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantWrap != nil && !errors.Is(err, tt.wantWrap) {
				t.Errorf("reconcilerCycleList() error = %v, want it to wrap %v", err, tt.wantWrap)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("reconcilerCycleList() databases = %q, want %q", got, tt.want)
			}
			if localDir != tt.wantLocalDir {
				t.Errorf("reconcilerCycleList() localDataDir = %v, want %v", localDir, tt.wantLocalDir)
			}
		})
	}
}

func TestReconcilerDueDuties(t *testing.T) {
	t.Parallel()
	obs := func(duty string, verdict reconcile.Verdict) reconcile.Observation {
		return reconcile.Observation{Duty: duty, Verdict: verdict}
	}
	rootErr := errors.New("the town state root is unset")
	tests := []struct {
		name             string
		obs              []reconcile.Observation
		townStateRootErr error
		want             []string
	}{
		{name: "a due backup is due", obs: []reconcile.Observation{obs("backup", reconcile.VerdictDue)}, want: []string{"backup"}},
		{name: "an overdue backup is due", obs: []reconcile.Observation{obs("backup", reconcile.VerdictOverdue)}, want: []string{"backup"}},
		{name: "a due archive is due", obs: []reconcile.Observation{obs("archive", reconcile.VerdictDue)}, want: []string{"archive"}},
		{name: "an overdue archive is due", obs: []reconcile.Observation{obs("archive", reconcile.VerdictOverdue)}, want: []string{"archive"}},
		{name: "a due gc names its database", obs: []reconcile.Observation{obs("gc:hq", reconcile.VerdictDue)}, want: []string{"gc:hq"}},
		{name: "an overdue gc names its database", obs: []reconcile.Observation{obs("gc:gastown", reconcile.VerdictOverdue)}, want: []string{"gc:gastown"}},
		{name: "a due town_state with a root is due", obs: []reconcile.Observation{obs("town_state", reconcile.VerdictDue)}, want: []string{"town_state"}},
		{name: "an overdue town_state with a root is due", obs: []reconcile.Observation{obs("town_state", reconcile.VerdictOverdue)}, want: []string{"town_state"}},
		{name: "an ok backup is left out", obs: []reconcile.Observation{obs("backup", reconcile.VerdictOK)}},
		{name: "an unknown archive is left out", obs: []reconcile.Observation{obs("archive", reconcile.VerdictUnknown)}},
		{name: "an unrelated duty is left out", obs: []reconcile.Observation{obs("dolt_backup", reconcile.VerdictOverdue)}},
		{name: "a bare gc is left out", obs: []reconcile.Observation{obs("gc", reconcile.VerdictDue)}},
		{name: "a gc with no database is left out", obs: []reconcile.Observation{obs("gc:", reconcile.VerdictOverdue)}},
		{name: "a town_state with no root is left out", obs: []reconcile.Observation{obs("town_state", reconcile.VerdictOverdue)}, townStateRootErr: rootErr},
		{name: "input order is kept", obs: []reconcile.Observation{
			obs("gc:zeta", reconcile.VerdictOverdue),
			obs("backup", reconcile.VerdictOK),
			obs("backup", reconcile.VerdictDue),
			obs("town_state", reconcile.VerdictDue),
		}, want: []string{"gc:zeta", "backup", "town_state"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := reconcilerDueDuties(tt.obs, tt.townStateRootErr); !slices.Equal(got, tt.want) {
				t.Errorf("reconcilerDueDuties() = %q, want %q", got, tt.want)
			}
		})
	}
}

// reconcilerStartDaemon is a daemon whose reconciler runs live, on the gc
// fakes, with setup applied to its seams first. Its list and dispatch seams
// record the running flag at each call into seen, as "list:true" or
// "dispatch:true".
func reconcilerStartDaemon(t *testing.T, setup func(d *Daemon)) (*Daemon, *gcFakes, *bytes.Buffer, *[]string) {
	t.Helper()
	d, logs := gcTestDaemon(t)
	f := withGCFakes(t, d)
	live := false
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		Reconciler: &config.ReconcilerConfig{Enabled: true, Shadow: &live},
	}}
	if setup != nil {
		setup(d)
	}
	var seen []string
	note := func(at string) { seen = append(seen, fmt.Sprintf("%s:%v", at, d.maintenanceGCRunning.Load())) }
	gcDBs, serverDBs := d.maint.gcDatabases, d.maint.serverDatabases
	d.maint.gcDatabases = func(dir string) ([]string, error) { note("list"); return gcDBs(dir) }
	d.maint.serverDatabases = func(sd *Daemon) ([]string, error) { note("list"); return serverDBs(sd) }
	d.maint.dispatch = func(fn func()) { note("dispatch"); fn() }
	return d, f, logs, &seen
}

// TestReconcilerCycleStartsWhenDue covers the start: a due duty dispatches one
// cycle over the listed databases, with the running flag set in the list call
// and at the dispatch; an all-ok set starts none and lists nothing.
func TestReconcilerCycleStartsWhenDue(t *testing.T) {
	t.Parallel()
	overdueBackup := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}
	allOK := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOK}}
	started := []string{"list:true", "dispatch:true"}
	tests := []struct {
		name     string
		obs      []reconcile.Observation
		external bool
		want     []string
	}{
		{"an overdue backup starts one cycle over the local databases", overdueBackup, false, started},
		{"an overdue backup starts one cycle over the server's databases", overdueBackup, true, started},
		{"an all-ok set starts none", allOK, false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, f, _, seen := reconcilerStartDaemon(t, nil)
			seedDutyRecord(t, d.config.TownRoot, gcTestNow)
			f.sizes = map[string]gcMeasure{"hq": {mib, mib}, "gastown": {mib, mib}}
			f.serverDBs = []string{"gastown", "hq"}
			d.maint.gcExternal = func(*Daemon) (bool, string) { return tt.external, "stub" }

			if got := d.reconcilerStartCycle(gcTestNow, tt.obs); got != (tt.want != nil) {
				t.Errorf("reconcilerStartCycle() = %v, want %v", got, tt.want != nil)
			}
			if !slices.Equal(*seen, tt.want) {
				t.Errorf("list and dispatch calls = %q, want %q", *seen, tt.want)
			}
			if tt.want != nil {
				if got := slices.Sorted(slices.Values(f.backupCalls)); !slices.Equal(got, []string{"gastown", "hq"}) {
					t.Errorf("cycle backed up %q, want the listed databases", got)
				}
			}
		})
	}
}

// TestReconcilerCycleRunsAgainstAnExternalServerInAPod covers the pod's cycle
// started by the reconciler: a due duty over an external server lists the
// server's databases, takes the night's backup of each and gc's the one the
// week alone makes due, over SQL (gt-lc16x3, gt-ihvaja).
func TestReconcilerCycleRunsAgainstAnExternalServerInAPod(t *testing.T) {
	t.Parallel()
	d, f, _, _ := reconcilerStartDaemon(t, func(d *Daemon) {
		d.podMode = true
	})
	seedDutyRecord(t, d.config.TownRoot, gcTestNow)
	f.serverDBs = []string{"hq"}
	d.maint.gcExternal = func(*Daemon) (bool, string) { return true, "Dolt server is externally managed" }
	// The server's data dir is not on this host, so only the week can make the
	// gc due: a two-hour-old seed would not be due.
	recordCatchUpGC(t, d, "hq", gcTestNow.Add(-8*24*time.Hour))
	obs := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}

	if !d.reconcilerStartCycle(gcTestNow, obs) {
		t.Fatal("reconcilerStartCycle() = false, want it to start the pod's cycle")
	}
	if got := strings.Join(f.backupCalls, ","); got != "hq" {
		t.Errorf("backup calls = %q, want hq: the cycle takes the night's backup", got)
	}
	if got := strings.Join(f.gcCalls, ","); got != "hq" {
		t.Errorf("gc calls = %q, want hq over SQL for the week alone", got)
	}
}

// TestReconcilerCycleRunsAtAnyHourWithNoWindow covers that the reconciler's
// start reads no window: with no scheduled_maintenance window key set and the
// daemon's clock at a mid-afternoon hour a 03:00 window would not name, a due
// duty still starts the cycle.
func TestReconcilerCycleRunsAtAnyHourWithNoWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 14, 0, 0, 0, time.UTC)
	d, f, _, _ := reconcilerStartDaemon(t, func(d *Daemon) {
		d.patrolConfig.Patrols.ScheduledMaintenance = &ScheduledMaintenanceConfig{Enabled: true}
		d.maint.now = func() time.Time { return now }
	})
	seedDutyRecord(t, d.config.TownRoot, now)
	f.sizes = map[string]gcMeasure{"hq": {631 * mib, 500 * mib}}
	recordCatchUpGC(t, d, "hq", now.Add(-2*time.Hour))
	obs := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}

	if !d.reconcilerStartCycle(now, obs) {
		t.Fatal("reconcilerStartCycle() = false, want it to start a cycle outside any window")
	}
	if !slices.Contains(f.gcCalls, "hq") {
		t.Errorf("gc calls = %q, want hq: the start does not wait for a window", f.gcCalls)
	}
}

// TestReconcilerCycleReadFails covers the refusals: a failed or empty database
// list returns false, logs the error, dispatches nothing and leaves the running
// flag clear, so the next pass can start.
func TestReconcilerCycleReadFails(t *testing.T) {
	t.Parallel()
	listErr := errors.New("the lister failed")
	overdueBackup := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}
	tests := []struct {
		name     string
		external bool
		fail     func(d *Daemon)
		wantLog  string
	}{
		{"a failed local list starts nothing", false, func(d *Daemon) {
			d.maint.gcDatabases = func(string) ([]string, error) { return nil, listErr }
		}, "the lister failed"},
		{"an empty local list starts nothing", false, func(d *Daemon) {
			d.maint.gcDatabases = func(string) ([]string, error) { return nil, nil }
		}, "found no databases"},
		{"a failed server list starts nothing", true, func(d *Daemon) {
			d.maint.serverDatabases = func(*Daemon) ([]string, error) { return nil, listErr }
		}, "the lister failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _, logs, seen := reconcilerStartDaemon(t, tt.fail)
			seedDutyRecord(t, d.config.TownRoot, gcTestNow)
			d.maint.gcExternal = func(*Daemon) (bool, string) { return tt.external, "stub" }

			if d.reconcilerStartCycle(gcTestNow, overdueBackup) {
				t.Fatalf("reconcilerStartCycle() = true, want false on a failed list")
			}
			if want := []string{"list:true"}; !slices.Equal(*seen, want) {
				t.Errorf("list and dispatch calls = %q, want %q (no dispatch)", *seen, want)
			}
			if d.maintenanceGCRunning.Load() {
				t.Errorf("running flag left set after a failed list")
			}
			if !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log = %q, want it to name %q", logs.String(), tt.wantLog)
			}
		})
	}
}

// TestMaintenanceGCReconcilerCycleNamesItself pins that a cycle the reconciler
// starts names itself in the maintenance flag's holder (gt-iukjfo): a gc tick
// refused beside it names the cycle, the name clears when the cycle ends, and a
// failed database list clears it before the flag is released.
func TestMaintenanceGCReconcilerCycleNamesItself(t *testing.T) {
	t.Parallel()
	overdueBackup := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}

	t.Run("a reconciler cycle's hold names the cycle", func(t *testing.T) {
		t.Parallel()
		d, f, logs, _ := reconcilerStartDaemon(t, nil)
		seedDutyRecord(t, d.config.TownRoot, gcTestNow)
		f.sizes = map[string]gcMeasure{"hq": {mib, mib}}
		// Capture the dispatched body so the flag stays held while the test
		// refuses a tick beside it.
		var cycle func()
		d.maint.dispatch = func(fn func()) { cycle = fn }

		if !d.reconcilerStartCycle(gcTestNow, overdueBackup) {
			t.Fatal("reconcilerStartCycle() = false, want it to start a cycle")
		}
		if cycle == nil {
			t.Fatal("reconcilerStartCycle dispatched no cycle")
		}

		logs.Reset()
		d.startMaintenanceGC([]string{"hq"}, nil, true)
		want := "scheduled_maintenance: the maintenance flag is held by gc cycle — skipping this tick"
		if got := strings.TrimSpace(logs.String()); got != want {
			t.Errorf("the refused tick logged %q, want %q", got, want)
		}

		cycle()
		if holder, _ := d.maintenanceFlagHolder.Load().(string); holder != "" {
			t.Errorf("the holder %q outlived the cycle", holder)
		}
		if d.maintenanceGCRunning.Load() {
			t.Error("the flag is still held after the cycle ended")
		}
	})

	t.Run("a failed list clears the holder", func(t *testing.T) {
		t.Parallel()
		d, _, _, _ := reconcilerStartDaemon(t, func(d *Daemon) {
			d.maint.gcDatabases = func(string) ([]string, error) {
				return nil, errors.New("the lister failed")
			}
		})
		seedDutyRecord(t, d.config.TownRoot, gcTestNow)

		if d.reconcilerStartCycle(gcTestNow, overdueBackup) {
			t.Fatal("reconcilerStartCycle() = true, want false on a failed list")
		}
		if holder, _ := d.maintenanceFlagHolder.Load().(string); holder != "" {
			t.Errorf("the holder %q survived a failed list", holder)
		}
		if d.maintenanceGCRunning.Load() {
			t.Error("the flag is still held after a failed list")
		}
	})
}
