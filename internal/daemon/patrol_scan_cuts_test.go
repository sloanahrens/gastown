package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// TestPatrolScanCutsEachRig: a nil context checks every rig in order, no rigs
// check nothing, and a cancel during the first check ends the walk after it
// (gt-41squ4).
func TestPatrolScanCutsEachRig(t *testing.T) {
	t.Parallel()

	t.Run("nil context", func(t *testing.T) {
		var got []string
		(&Daemon{}).eachCutRig([]string{"alpha", "beta", "gamma"}, func(rig string) { got = append(got, rig) })
		if want := []string{"alpha", "beta", "gamma"}; !slices.Equal(got, want) {
			t.Fatalf("checked %v, want %v", got, want)
		}
	})
	t.Run("no rigs", func(t *testing.T) {
		calls := 0
		(&Daemon{}).eachCutRig(nil, func(string) { calls++ })
		if calls != 0 {
			t.Fatalf("made %d checks, want none", calls)
		}
	})
	t.Run("cancel during first check", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var got []string
		(&Daemon{ctx: ctx}).eachCutRig([]string{"alpha", "beta", "gamma"}, func(rig string) {
			got = append(got, rig)
			cancel()
		})
		if want := []string{"alpha"}; !slices.Equal(got, want) {
			t.Fatalf("checked %v, want %v", got, want)
		}
	})
}

// TestPatrolScanCutsLog: a quiet report logs nothing, and a finding and an
// error log their two lines without the summary. (gt-ntva1l)
func TestPatrolScanCutsLog(t *testing.T) {
	t.Parallel()

	var quiet bytes.Buffer
	(&Daemon{logger: log.New(&quiet, "", 0)}).logPatrolCutReport(patrolscan.Report{Rig: "gastown", Checked: 3})
	if got := quiet.String(); got != "" {
		t.Errorf("a quiet report logged %q, want nothing", got)
	}

	var loud bytes.Buffer
	(&Daemon{logger: log.New(&loud, "", 0)}).logPatrolCutReport(patrolscan.Report{
		Rig:      "gastown",
		Checked:  2,
		Findings: []patrolscan.Finding{{Kind: "seat", Subject: "furiosa", Outcome: patrolscan.OutcomeRestarted}},
		Errors:   []string{"listing polecats: boom"},
	})
	want := "patrol_scan: gastown: seat furiosa: restarted\npatrol_scan: gastown: error: listing polecats: boom\n"
	if got := loud.String(); got != want {
		t.Fatalf("a report with a finding and an error logged %q, want %q (no summary line)", got, want)
	}
}

// TestPatrolScanCutsSweep: a sweep logs the rig it cannot list and still
// revives and logs the next rig's old cut seat, recording no patrol run (gt-4eehyd).
func TestPatrolScanCutsSweep(t *testing.T) {
	t.Parallel()
	const rig, name = "myr", "mycat"
	d, logs := newOverrunDaemon(t, false)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	d.clock = clockwork.NewFakeClockAt(now)
	d.prefixRegistryFn = rigPrefixes(rig)
	d.readSandboxRecord = func(_ string, s string) (session.SandboxRecord, bool, error) {
		return session.SandboxRecord{Session: s, Rig: rig, Polecat: name}, s == rig+"-"+name, nil
	}
	d.sandboxStreamCutAtFn = func(string, session.SandboxRecord) (bool, time.Time, error) {
		return true, now.Add(-6 * time.Minute), nil
	}
	var restarts []string
	d.restartSeatFn = func(s supervisor.Seat) error { restarts = append(restarts, s.SessionName()); return nil }
	d.notifier = notifyfake.New()
	b := newWorkBD(t)
	b.seed("gt-cutwork", "in_progress", now)
	d.openWorkBeads = b.open
	town := d.config.TownRoot
	// alpha's polecats path is a file, so the earlier rig cannot be listed.
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(town, rig, "polecats", name), 0o755))
	must(os.MkdirAll(filepath.Join(town, "alpha"), 0o755))
	must(os.WriteFile(filepath.Join(town, "alpha", "polecats"), nil, 0o644))

	d.sweepCuts(&patrolScanHost{d: d}, []string{"alpha", rig})

	if len(restarts) != 1 || restarts[0] != rig+"-"+name {
		t.Fatalf("restarts = %v, want only %s/%s revived", restarts, rig, name)
	}
	if got := logs.String(); !strings.Contains(got, "patrol_scan: alpha: error: listing polecats:") ||
		!strings.Contains(got, "patrol_scan: "+rig+": seat "+name+": revived (patrol scan: revived gt-cutwork") {
		t.Errorf("sweep log = %q, want the alpha listing error and %s/%s revived", got, rig, name)
	}
	if at, ok, err := loadPatrolLastRun(town, "patrol_scan"); err != nil || ok || !d.patrolScanRun.last().IsZero() {
		t.Errorf("the sweep recorded patrol_scan: disk %v, %v (err %v); want none", at, ok, err)
	}
}

// TestPatrolScanCutsTrigger: a free flag runs one cut sweep and then the
// sandbox record pass, and the sweep releases the flag; a held flag runs
// neither, leaves the sweep owed and logs the deferral; an inactive patrol runs
// neither and owes nothing, and a nil config runs nothing (gt-pgdyvf,
// gt-gyyh72, gt-fcc1d9). Each case runs in a synctest bubble, so synctest.Wait
// joins the sweep goroutine that patrolScanCycles tracks without a wall-clock wait.
func TestPatrolScanCutsTrigger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		active bool
		held   bool
		swept  bool
		owed   bool
	}{
		{name: "free flag", active: true, swept: true},
		{name: "held flag", active: true, held: true, owed: true},
		{name: "inactive patrol", active: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// One registry record from the record pass's own fakes: the fixed
				// clock, the fake tmux and the gateway answer that says the sandbox
				// is gone, so a pass that ran removes the record and logs it.
				r := newRecordReap(t, recordReapOpts{age: sandboxRecordGrace + time.Minute, gateway: "gw1"})
				town := r.town
				d := r.host.d
				d.sandboxExists = r.host.sandboxExists
				d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
					PatrolScan: &PatrolScanConfig{Enabled: tc.active},
				}}
				registerTestRigs(t, town, map[string]string{"alpha": "al"})
				// alpha's polecats path is a file, so the sweep cannot list it
				// and logs the error: a sweep that ran is visible in the log.
				mustMkdirAll(t, filepath.Join(town, "alpha"))
				writeFile(t, filepath.Join(town, "alpha", "polecats"), "")
				d.rigBeadShowFn = func(_, id string) (*beads.Issue, error) {
					return &beads.Issue{ID: id}, nil
				}
				d.patrolScanRunning.Store(tc.held)

				d.triggerPatrolScanCuts()
				synctest.Wait()

				if got, want := strings.Contains(r.logs.String(), "patrol_scan: alpha: error: "), tc.swept; got != want {
					t.Errorf("log = %q; swept alpha = %v, want %v", r.logs.String(), got, want)
				}
				want := "patrol_scan: sandbox record " + recordReapSession + " removed: the gateway has no such sandbox"
				if got := strings.Contains(r.logs.String(), want); got != tc.swept {
					t.Errorf("log = %q; the record pass ran = %v, want %v", r.logs.String(), got, tc.swept)
				}
				wantLeft := 1
				if tc.swept {
					wantLeft = 0
				}
				if left := len(session.ListSandboxSessions(town)); left != wantLeft {
					t.Errorf("registry records left = %d, want %d", left, wantLeft)
				}
				if got := d.patrolScanRunning.Load(); got != tc.held {
					t.Errorf("patrolScanRunning = %v after the trigger, want %v: the sweep releases the flag it took and leaves a held one alone", got, tc.held)
				}
				if got := d.patrolScanSweepOwed.Load(); got != tc.owed {
					t.Errorf("patrolScanSweepOwed = %v after the trigger, want %v: a sweep refused by a held flag stays owed", got, tc.owed)
				}
				if got := strings.Contains(r.logs.String(), owedDeferredLine); got != tc.owed {
					t.Errorf("log = %q; the deferred line logged = %v, want %v", r.logs.String(), got, tc.owed)
				}
			})
		})
	}

	// A nil config runs neither sweep: the record pass reads the town through
	// d.config, so without the guard it would panic.
	t.Run("nil config", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := newRecordReap(t, recordReapOpts{age: sandboxRecordGrace + time.Minute, gateway: "gw1"})
			d := r.host.d
			d.sandboxExists = r.host.sandboxExists
			d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
				PatrolScan: &PatrolScanConfig{Enabled: true},
			}}
			d.config = nil
			d.triggerPatrolScanCuts()
			synctest.Wait()
			if got := r.logs.String(); got != "" {
				t.Errorf("log = %q, want nothing: a nil config runs neither sweep", got)
			}
			if left := len(session.ListSandboxSessions(r.town)); left != 1 {
				t.Errorf("registry records left = %d, want 1: a nil config removes no record", left)
			}
		})
	})
}

// TestPatrolScanCutsAll: an active patrol sweeps its rigs, and an inactive
// patrol and a nil config read no seat (gt-rzaxho).
func TestPatrolScanCutsAll(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		on, cfg bool
		name    string
	}{
		{true, true, "active patrol"},
		{false, true, "inactive patrol"},
		{true, false, "nil config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			registerTestRigs(t, town, map[string]string{"alpha": "al"})
			// alpha is a rig dir whose polecats path is a file, so listing fails.
			mustMkdirAll(t, filepath.Join(town, "alpha"))
			writeFile(t, filepath.Join(town, "alpha", "polecats"), "")
			var buf bytes.Buffer
			d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&buf, "", 0), patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{PatrolScan: &PatrolScanConfig{Enabled: tc.on}}}}
			if !tc.cfg {
				d.config = nil
			}
			d.rigBeadShowFn = func(_, id string) (*beads.Issue, error) { return &beads.Issue{ID: id}, nil }
			d.patrolScanCuts(&patrolScanHost{d: d})
			if got, want := buf.String(), "patrol_scan: alpha: error: "; strings.Contains(got, want) != (tc.on && tc.cfg) {
				t.Errorf("log = %q; swept alpha = %v, want %v", got, strings.Contains(got, want), tc.on && tc.cfg)
			}
		})
	}
}

// TestPatrolScanCutsCheck pins the check a patrol_scan tick that is not the
// boot scan runs (gt-op46n0): a due check starts only the full pass, and a check
// that starts no full pass runs one cut sweep.
func TestPatrolScanCutsCheck(t *testing.T) {
	t.Parallel()

	t.Run("a due check starts only the full pass", func(t *testing.T) {
		t.Parallel()
		swept := false
		patrolScanCheckDue(func() bool { return true }, func() { swept = true })
		if swept {
			t.Error("a due check ran the cut sweep, want only the full pass")
		}
	})

	t.Run("a check that is not due runs the sweep", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			town := t.TempDir()
			registerTestRigs(t, town, map[string]string{"alpha": "al"})
			// alpha's polecats path is a file, so the sweep cannot list it and
			// logs the error: a sweep that ran is visible in the log.
			mustMkdirAll(t, filepath.Join(town, "alpha"))
			writeFile(t, filepath.Join(town, "alpha", "polecats"), "")
			savePatrolLastRunForTest(t, town, time.Now())
			var buf bytes.Buffer
			d := &Daemon{
				config: &Config{TownRoot: town},
				logger: log.New(&buf, "", 0),
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
					PatrolScan: &PatrolScanConfig{Enabled: true}}},
			}
			d.rigBeadShowFn = func(_, id string) (*beads.Issue, error) { return &beads.Issue{ID: id}, nil }
			d.triggerPatrolScanCheckDue()
			synctest.Wait()
			if got := buf.String(); !strings.Contains(got, "patrol_scan: not due") ||
				!strings.Contains(got, "patrol_scan: alpha: error: listing polecats:") {
				t.Errorf("log = %q, want the not-due line and the cut sweep's alpha error", got)
			}
		})
	})
}

// TestTickWhileOffT4PatrolScan: the tick's due gate and cut sweep log only while
// patrol_scan is on.
func TestTickWhileOffT4PatrolScan(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint("on=", on), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				town := t.TempDir()
				registerTestRigs(t, town, map[string]string{"alpha": "al"})
				// alpha's polecats path is a file, so the cut sweep logs a listing error.
				mustMkdirAll(t, filepath.Join(town, "alpha"))
				writeFile(t, filepath.Join(town, "alpha", "polecats"), "")
				savePatrolLastRunForTest(t, town, time.Now())
				var buf bytes.Buffer
				d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&buf, "", 0),
					patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{PatrolScan: &PatrolScanConfig{Enabled: on}}}}
				d.rigBeadShowFn = func(_, id string) (*beads.Issue, error) { return &beads.Issue{ID: id}, nil }
				d.triggerPatrolScanCheckDue()
				synctest.Wait()
				if got := strings.Contains(buf.String(), "patrol_scan: alpha: error: "); got != on {
					t.Errorf("log = %q with patrol_scan on=%v", buf.String(), on)
				}
			})
		})
	}
}

// TestRunPatrolScanUsesTheGateCheckSeam: the daemon's own patrol_scan pass runs
// its timer gate check through patrolScanGateRunner, so a due tick with no rigs
// starts no bd (gt-3kuzxx). The town database is the rig "".
func TestRunPatrolScanUsesTheGateCheckSeam(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var buf bytes.Buffer
		var calls []string
		d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(&buf, "", 0),
			patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{PatrolScan: &PatrolScanConfig{Enabled: true}}}}
		d.patrolScanGateRunner = func(rig, gateType string) (string, error) {
			calls = append(calls, fmt.Sprintf("rig=%q gate=%s", rig, gateType))
			return "", nil
		}
		d.runPatrolScan()
		synctest.Wait()
		if !slices.Contains(calls, `rig="" gate=timer`) {
			t.Errorf("gate check calls = %q, want the town database's timer check; log = %q", calls, buf.String())
		}
	})
}

// TestPatrolGuardPatrolScanCuts: a panic in the cut pass goroutine ends the
// pass, not the daemon. The record pass panics at its gateway seam, so the
// panic is recorded as patrol:patrol_scan_cuts and the running flag is released
// (gt-5s29no). synctest.Wait joins the goroutine, whose defers run the guard.
func TestPatrolGuardPatrolScanCuts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRecordReap(t, recordReapOpts{age: sandboxRecordGrace + time.Minute, gateway: "gw1"})
		d := r.host.d
		d.sandboxExists = func(string, string) (bool, error) { panic("patrol_scan_cuts boom") }
		d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			PatrolScan: &PatrolScanConfig{Enabled: true},
		}}

		d.triggerPatrolScanCuts()
		synctest.Wait()

		if d.patrolScanRunning.Load() {
			t.Error("patrolScanRunning is still true after the pass panicked")
		}
		recs := d.heartbeatPanics.since(time.Time{})
		if len(recs) != 1 || recs[0].step != "patrol:patrol_scan_cuts" || recs[0].value != "patrol_scan_cuts boom" {
			t.Errorf("heartbeat panics = %+v, want one patrol:patrol_scan_cuts record for the sandbox panic", recs)
		}
	})
}
