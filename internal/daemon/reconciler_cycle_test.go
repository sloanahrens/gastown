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
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/reconcile"
	"github.com/steveyegge/gastown/internal/ring/ringtest"
)

// TestReconcilerCycleWanted covers which due duties a maintenance cycle may
// start for: a live patrol names them, while a shadow patrol and a set running
// flag each answer nothing. A town ESTOP or a Waned Ring names the backup-class
// duties and no gc, while the boot gate names nothing; the town_state duty is
// left out when its root cannot be read.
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
		{"a town ESTOP names the backup duty", func(t *testing.T, d *Daemon) {
			if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
				t.Fatal(err)
			}
		}, overdueBackup, []string{config.ReconcilerDutyBackup}},
		{"a town ESTOP names town_state with a readable root", func(t *testing.T, d *Daemon) {
			if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(t.TempDir(), "town-state")
			d.patrolConfig.Patrols.ScheduledMaintenance = &ScheduledMaintenanceConfig{TownStateBackupRoot: &root}
		}, overdueTownState, []string{config.ReconcilerDutyTownState}},
		{"a waned Ring names the backup duty", func(t *testing.T, d *Daemon) {
			withStandbyRingKey(t, d)
			ringtest.Waned(t, d.config.TownRoot, standbyKey, now)
		}, overdueBackup, []string{config.ReconcilerDutyBackup}},
		{"a standing-by town names no gc duty", func(t *testing.T, d *Daemon) {
			if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
				t.Fatal(err)
			}
		}, []reconcile.Observation{
			{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue},
			{Duty: config.ReconcilerDutyGC + ":hq", Verdict: reconcile.VerdictOverdue},
		}, []string{config.ReconcilerDutyBackup}},
		{"the boot gate names nothing", func(t *testing.T, d *Daemon) {
			dolt := &fakeProbe{}
			gate, _ := bootGateOver(t, now, dolt.probe("dolt"))
			d.bootGate = gate
		}, overdueBackup, nil},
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

// TestReconcilerCyclePlanCarriesBackupOnly covers the plan the cycle start
// reads: under a town ESTOP it is backup-only, names the standby and drops the
// gc duty; with no standby it keeps the gc duty and is not backup-only; under
// the boot gate it names no duty at all (gt-vejzoo).
func TestReconcilerCyclePlanCarriesBackupOnly(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	live := false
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
	overdueBackupAndGC := []reconcile.Observation{
		{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue},
		{Duty: config.ReconcilerDutyGC + ":hq", Verdict: reconcile.VerdictOverdue},
	}

	t.Run("an ESTOP makes the plan backup-only and drops the gc duty", func(t *testing.T) {
		t.Parallel()
		d := liveDaemon(t)
		if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
			t.Fatal(err)
		}
		plan := d.reconcilerCyclePlan(now, overdueBackupAndGC)
		if !plan.BackupOnly {
			t.Error("plan.BackupOnly = false, want true under an ESTOP")
		}
		if want := "town ESTOP active (" + estop.FilePath(d.config.TownRoot) + ")"; plan.Standby != want {
			t.Errorf("plan.Standby = %q, want %q", plan.Standby, want)
		}
		if want := []string{config.ReconcilerDutyBackup}; !slices.Equal(plan.Duties, want) {
			t.Errorf("plan.Duties = %q, want %q: a standby names no gc duty", plan.Duties, want)
		}
	})

	t.Run("no standby keeps the gc duty and is not backup-only", func(t *testing.T) {
		t.Parallel()
		d := liveDaemon(t)
		plan := d.reconcilerCyclePlan(now, overdueBackupAndGC)
		if plan.BackupOnly {
			t.Error("plan.BackupOnly = true, want false with no standby")
		}
		if plan.Standby != "" {
			t.Errorf("plan.Standby = %q, want empty with no standby", plan.Standby)
		}
		if want := []string{config.ReconcilerDutyBackup, config.ReconcilerDutyGC + ":hq"}; !slices.Equal(plan.Duties, want) {
			t.Errorf("plan.Duties = %q, want %q", plan.Duties, want)
		}
	})

	t.Run("the boot gate names nothing", func(t *testing.T) {
		t.Parallel()
		d := liveDaemon(t)
		dolt := &fakeProbe{}
		gate, _ := bootGateOver(t, now, dolt.probe("dolt"))
		d.bootGate = gate
		if plan := d.reconcilerCyclePlan(now, overdueBackupAndGC); len(plan.Duties) != 0 || plan.BackupOnly {
			t.Errorf("plan = %+v, want no duties and not backup-only under the boot gate", plan)
		}
	})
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

// TestReconcilerCycleUnderAStandbyEscalatesAnExternalListFailure covers a
// standby cycle whose list fails or is empty: an external server's list is the
// whole backup's database set, so it escalates once, as the old standby path
// did, and starts no backup; a local server's failure is only logged
// (gt-jgtk0c).
func TestReconcilerCycleUnderAStandbyEscalatesAnExternalListFailure(t *testing.T) {
	t.Parallel()
	listErr := errors.New("dolt is not answering")
	overdueBackup := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}
	tests := []struct {
		name      string
		external  bool
		fail      func(d *Daemon)
		wantCause string
	}{
		{"an external list failure escalates", true, func(d *Daemon) {
			d.maint.serverDatabases = func(*Daemon) ([]string, error) { return nil, listErr }
		}, "dolt is not answering"},
		{"an external empty list escalates", true, func(d *Daemon) {
			d.maint.serverDatabases = func(*Daemon) ([]string, error) { return nil, nil }
		}, "the Dolt server serves no databases"},
		{"a local list failure only logs", false, func(d *Daemon) {
			d.maint.gcDatabases = func(string) ([]string, error) { return nil, listErr }
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, f, logs, _ := reconcilerStartDaemon(t, func(d *Daemon) {
				tt.fail(d)
				if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
					t.Fatal(err)
				}
			})
			seedDutyRecord(t, d.config.TownRoot, gcTestNow)
			d.maint.gcExternal = func(*Daemon) (bool, string) { return tt.external, "stub" }

			if d.reconcilerStartCycle(gcTestNow, overdueBackup) {
				t.Fatal("reconcilerStartCycle() = true, want false on a failed list")
			}
			if len(f.backupCalls) != 0 {
				t.Errorf("backup calls = %v, want none: no backup starts on a failed list", f.backupCalls)
			}
			if tt.wantCause == "" {
				if len(f.escalations) != 0 {
					t.Errorf("escalations = %q, want none: a local server's failure is only logged", f.escalations)
				}
			} else if len(f.escalations) != 1 {
				t.Errorf("escalations = %q, want exactly one", f.escalations)
			} else if got := f.escalations[0]; !strings.Contains(got, "nightly backup") || !strings.Contains(got, tt.wantCause) {
				t.Errorf("escalation = %q, want it to name the nightly backup and %q", got, tt.wantCause)
			}
			if n := strings.Count(logs.String(), "reconciler: no maintenance cycle:"); n != 1 {
				t.Errorf("the failed-list log ran %d time(s), want once; log:\n%s", n, logs.String())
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

// TestReconcilerCycleFlagHeldLogsOncePerHolder covers a held flag's refusal: the
// holder is named once, named or unnamed (gt-y93ft9).
func TestReconcilerCycleFlagHeldLogsOncePerHolder(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, holder, want string }{
		{"a named holder", maintenanceGCHolder, "scheduled_maintenance: the maintenance flag is held by gc cycle — skipping this tick"},
		{"an unnamed hold", "", "scheduled_maintenance: the maintenance flag is held by another maintenance task — skipping this tick"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _, logs, _ := reconcilerStartDaemon(t, nil)
			d.maintenanceGCRunning.Store(true)
			d.maintenanceFlagHolder.Store(tt.holder)
			obs := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}
			if d.reconcilerStartCycle(gcTestNow, obs) || d.reconcilerStartCycle(gcTestNow, obs) {
				t.Fatal("reconcilerStartCycle() = true, want false: the flag is held")
			}
			if n := strings.Count(logs.String(), tt.want); n != 1 {
				t.Errorf("the held-flag line ran %d time(s) over two calls, want once; log:\n%s", n, logs.String())
			}
		})
	}
}

// TestReconcilerCycleFlagHeldLogsANewHolder pins a held flag's new holder
// logging its own line (gt-p9me5z).
func TestReconcilerCycleFlagHeldLogsANewHolder(t *testing.T) {
	t.Parallel()
	d, _, logs, _ := reconcilerStartDaemon(t, nil)
	obs := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}
	d.maintenanceGCRunning.Store(true)
	d.maintenanceFlagHolder.Store(maintenanceGCHolder)
	d.reconcilerStartCycle(gcTestNow, obs)
	d.reconcilerStartCycle(gcTestNow, obs)
	d.maintenanceFlagHolder.Store("squash run of hq")
	d.reconcilerStartCycle(gcTestNow, obs)
	wantGC := "scheduled_maintenance: the maintenance flag is held by gc cycle — skipping this tick"
	wantSquash := "scheduled_maintenance: the maintenance flag is held by squash run of hq — skipping this tick"
	if g, s := strings.Count(logs.String(), wantGC), strings.Count(logs.String(), wantSquash); g != 1 || s != 1 {
		t.Errorf("held-flag lines = %d gc cycle, %d squash run of hq, want 1 each; log:\n%s", g, s, logs.String())
	}
}

// TestReconcilerCycleFlagHeldLogsAgainAfterRelease pins a released flag, taken
// anew, logging again (gt-p9me5z).
func TestReconcilerCycleFlagHeldLogsAgainAfterRelease(t *testing.T) {
	t.Parallel()
	d, _, logs, _ := reconcilerStartDaemon(t, nil)
	obs := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}
	d.maintenanceGCRunning.Store(true)
	d.maintenanceFlagHolder.Store(maintenanceGCHolder)
	d.reconcilerStartCycle(gcTestNow, obs)
	// Released: a start forgets the latch, and nothing is due to start.
	d.maintenanceGCRunning.Store(false)
	d.reconcilerStartCycle(gcTestNow, []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOK}})
	d.maintenanceGCRunning.Store(true)
	d.reconcilerStartCycle(gcTestNow, obs)
	want := "scheduled_maintenance: the maintenance flag is held by gc cycle — skipping this tick"
	if n := strings.Count(logs.String(), want); n != 2 {
		t.Errorf("the held-flag line ran %d time(s), want twice; log:\n%s", n, logs.String())
	}
}

// TestReconcilerCycleFlagHeldQuietCases covers the passes that say nothing
// about a held flag: a free flag, a shadow pass and a pass with no due duty.
func TestReconcilerCycleFlagHeldQuietCases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		shadow bool
		held   bool
		obs    []reconcile.Observation
	}{
		{"a free flag starts a cycle", false, false, []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}},
		{"a held flag under a shadow reconciler says nothing", true, true, []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}}},
		{"a held flag with no due duty says nothing", false, true, []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOK}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, f, logs, _ := reconcilerStartDaemon(t, nil)
			seedDutyRecord(t, d.config.TownRoot, gcTestNow)
			f.sizes = map[string]gcMeasure{"gastown": {mib, mib}, "hq": {mib, mib}}
			if tt.shadow {
				d.patrolConfig.Patrols.Reconciler = &config.ReconcilerConfig{Enabled: true}
			}
			if tt.held {
				d.maintenanceGCRunning.Store(true)
				d.maintenanceFlagHolder.Store(maintenanceGCHolder)
			}
			if got := d.reconcilerStartCycle(gcTestNow, tt.obs); got == tt.held {
				t.Fatalf("reconcilerStartCycle() = %v, want %v", got, !tt.held)
			}
			if strings.Contains(logs.String(), "the maintenance flag is held by") {
				t.Errorf("log names a held flag, want none:\n%s", logs.String())
			}
		})
	}
}

// TestReconcilerCycleUnderAStandbyBacksUpAndRunsNothingElse covers a standby
// start: under a town ESTOP an overdue backup and gc start one backup-only
// cycle that archives and backs up each database and takes the town-state step,
// but runs no gc and starts no seat, session or bead write (gt-vejzoo).
func TestReconcilerCycleUnderAStandbyBacksUpAndRunsNothingElse(t *testing.T) {
	t.Parallel()
	d, f, logs, _ := reconcilerStartDaemon(t, func(d *Daemon) {
		d.patrolConfig.Patrols.ScheduledMaintenance = &ScheduledMaintenanceConfig{ArchiveDir: t.TempDir(), TownStateBackupRoot: nightlyRoot(t.TempDir())}
	})
	withArchiveFakes(d, f, nil, nil)
	var townSteps int
	d.townStateNightlyStep = func(string, time.Time) error { townSteps++; return nil }
	seedDutyRecord(t, d.config.TownRoot, gcTestNow)
	f.sizes = map[string]gcMeasure{"gastown": {mib, mib}, "hq": {mib, mib}}
	if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
		t.Fatal(err)
	}
	obs := []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}, {Duty: config.ReconcilerDutyGC + ":hq", Verdict: reconcile.VerdictOverdue}}

	if !d.reconcilerStartCycle(gcTestNow, obs) {
		t.Fatal("reconcilerStartCycle() = false, want the standby start to dispatch a backup-only cycle")
	}

	for _, db := range []string{"gastown", "hq"} {
		archived, backedUp := slices.Index(f.events, "archive "+db), slices.Index(f.events, "backup "+db)
		if archived < 0 || backedUp < 0 || archived > backedUp {
			t.Errorf("events = %v: want %s archived before its backup", f.events, db)
		}
	}
	if townSteps != 1 {
		t.Errorf("town-state step ran %d time(s), want 1", townSteps)
	}
	if len(f.gcCalls) != 0 {
		t.Errorf("gc calls = %v, want none in a standby cycle", f.gcCalls)
	}
	if len(f.escalations) != 0 {
		t.Errorf("escalations = %v, want none: the standby cycle starts no seat, session or bead write", f.escalations)
	}
	rec, ok := d.notifier.(*notifyfake.Recorder)
	if !ok {
		t.Fatalf("daemon notifier = %T, want *notifyfake.Recorder", d.notifier)
	}
	if nudge, mail, esc := len(rec.Nudges()), len(rec.Mails()), len(rec.Escalations()); nudge+mail+esc != 0 {
		t.Errorf("notifications = %d nudge(s), %d mail(s), %d escalation(s), want none: the standby cycle starts no seat, session or bead write", nudge, mail, esc)
	}
	if !strings.Contains(logs.String(), "reconciler: started the maintenance cycle (backup-only, standing by: ") {
		t.Errorf("log does not name the backup-only cycle:\n%s", logs.String())
	}
}

// TestReconcilerStartCycleFlagFollowsThePlan covers the flag the start
// dispatches with: it is the one the plan chose with its duties, so a standby
// that clears between the plan and the dispatch cannot loosen it, while an
// ESTOP raised after the plan tightens it to backup-only (gt-2ld8e9). Each
// case flips the standby inside the backupRoot seam, which the start reads
// after the plan and before the dispatch.
func TestReconcilerStartCycleFlagFollowsThePlan(t *testing.T) {
	t.Parallel()
	obs := []reconcile.Observation{
		{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue},
		{Duty: config.ReconcilerDutyGC + ":hq", Verdict: reconcile.VerdictOverdue},
	}
	startDaemon := func(t *testing.T) (*Daemon, *gcFakes, *bytes.Buffer) {
		t.Helper()
		d, f, logs, _ := reconcilerStartDaemon(t, func(d *Daemon) {
			d.patrolConfig.Patrols.ScheduledMaintenance = &ScheduledMaintenanceConfig{
				ArchiveDir: t.TempDir(), TownStateBackupRoot: nightlyRoot(t.TempDir()),
			}
		})
		withArchiveFakes(d, f, nil, nil)
		d.townStateNightlyStep = func(string, time.Time) error { return nil }
		mustNoErr(t, WriteDutyState(d.config.TownRoot, gcTestNow, obs, nil))
		f.sizes = map[string]gcMeasure{"hq": {631 * mib, 500 * mib}}
		recordCatchUpGC(t, d, "hq", gcTestNow.Add(-2*time.Hour))
		return d, f, logs
	}

	t.Run("an ESTOP raised after the plan makes the cycle backup-only", func(t *testing.T) {
		t.Parallel()
		d, f, logs := startDaemon(t)
		flipStandbyInBackupRoot(t, d, f, func() error {
			return estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill")
		})

		if !d.reconcilerStartCycle(gcTestNow, obs) {
			t.Fatalf("reconcilerStartCycle() = false, want the backup-only cycle to start\nlogs:\n%s\ngc calls: %v", logs.String(), f.gcCalls)
		}
		if len(f.gcCalls) != 0 {
			t.Errorf("gc calls = %q, want none: an ESTOP raised after the plan tightens the cycle to backup-only", f.gcCalls)
		}
		if archived := slices.Index(f.events, "archive hq"); archived < 0 {
			t.Errorf("events = %v, want hq archived", f.events)
		}
		if backedUp := slices.Index(f.events, "backup hq"); backedUp < 0 {
			t.Errorf("events = %v, want hq backed up", f.events)
		}
		if !strings.Contains(logs.String(), "reconciler: ESTOP raised after the plan; dispatching backup-only") {
			t.Errorf("log does not name the late ESTOP:\n%s", logs.String())
		}
		if !strings.Contains(logs.String(), "(backup-only, ESTOP raised after the plan)") {
			t.Errorf("start line does not name the late ESTOP:\n%s", logs.String())
		}
	})

	t.Run("an ESTOP that clears after the plan keeps the cycle backup-only", func(t *testing.T) {
		t.Parallel()
		d, f, logs := startDaemon(t)
		if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
			t.Fatal(err)
		}
		flipStandbyInBackupRoot(t, d, f, func() error {
			return estop.Deactivate(d.config.TownRoot, false)
		})

		if !d.reconcilerStartCycle(gcTestNow, obs) {
			t.Fatalf("reconcilerStartCycle() = false, want the backup-only cycle to start\nlogs:\n%s\ngc calls: %v", logs.String(), f.gcCalls)
		}
		if len(f.gcCalls) != 0 {
			t.Errorf("gc calls = %q, want none: the flag followed the plan, not the cleared ESTOP", f.gcCalls)
		}
		if !strings.Contains(logs.String(), "(backup-only, standing by: ") {
			t.Errorf("log does not name the backup-only cycle:\n%s", logs.String())
		}
	})
}

// flipStandbyInBackupRoot runs flip once, the first time the start reads the
// backup root: that read sits after the plan and before the dispatch.
func flipStandbyInBackupRoot(t *testing.T, d *Daemon, f *gcFakes, flip func() error) {
	t.Helper()
	root, flipped := f.backupRoot, false
	d.maint.backupRoot = func() (string, error) {
		if !flipped {
			flipped = true
			if err := flip(); err != nil {
				t.Fatal(err)
			}
		}
		return root, nil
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
		d.startMaintenanceGC([]string{"hq"}, true)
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
