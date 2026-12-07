package daemon

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/doltbackup"
)

// catchUpNow is mid-afternoon the day after gcTestNow's window: outside the
// 03:00 window, with no backup taken since the daemon was down overnight
// (gt-wne04).
var catchUpNow = time.Date(2026, 10, 2, 15, 0, 0, 0, time.UTC)

func catchUpDaemon(t *testing.T) (*Daemon, *gcFakes) {
	t.Helper()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.sizes = map[string]gcMeasure{"gt": {633 * mib, 0}, "hq": {631 * mib, 0}}
	d.patrolConfig = gcModeConfig()
	d.maint.now = func() time.Time { return catchUpNow }
	d.maint.slotHolders = func(string) ([]string, error) { return nil, nil }
	return d, f
}

// recordCatchUpGC seeds a database's last patrol gc at.
func recordCatchUpGC(t *testing.T, d *Daemon, db string, at time.Time) {
	t.Helper()
	if err := recordMaintenanceGCRun(d.config.TownRoot, db, gcMeasure{}, gcMeasure{}, at); err != nil {
		t.Fatal(err)
	}
}

// catchUpGCDaemon is catchUpDaemon with a two-hour-old backup on disk and both
// databases gc'd two hours ago: the catch-up gc has nothing to wait for but a
// stale database. A test marks one stale with catchUpGCStale.
func catchUpGCDaemon(t *testing.T) (*Daemon, *gcFakes) {
	t.Helper()
	d, f := catchUpDaemon(t)
	at := catchUpNow.Add(-2 * time.Hour)
	d.maint.now = func() time.Time { return at }
	d.maintenanceBackup([]string{"gt", "hq"})
	d.maint.now = func() time.Time { return catchUpNow }
	recordCatchUpGC(t, d, "gt", at)
	recordCatchUpGC(t, d, "hq", at)
	f.backupCalls, f.events = nil, nil
	return d, f
}

// catchUpGCStale moves db's last gc past the catch-up age.
func catchUpGCStale(t *testing.T, d *Daemon, db string) {
	t.Helper()
	recordCatchUpGC(t, d, db, catchUpNow.Add(-maintenanceCatchUpGCAge-time.Hour))
}

// --- the catch-up gc (gt-uux5b) -----------------------------------------------

// Which databases a catch-up gc takes: past the catch-up age, or never gc'd.
// The window's weekly trigger is not enough out of window — a database a week
// off its gc waits for the window.
func TestCatchUpGCDue(t *testing.T) {
	t.Parallel()
	st := maintenanceGCState{LastGC: map[string]time.Time{
		"never":  {},
		"fresh":  catchUpNow.Add(-48 * time.Hour),
		"weekly": catchUpNow.Add(-maintenanceGCWeekly - time.Hour),
		"stale":  catchUpNow.Add(-maintenanceCatchUpGCAge - time.Minute),
		"exact":  catchUpNow.Add(-maintenanceCatchUpGCAge),
	}}
	got := catchUpGCDue(catchUpNow, []string{"never", "fresh", "weekly", "stale", "exact"}, st)
	if want := "never,stale,exact"; strings.Join(got, ",") != want {
		t.Errorf("catchUpGCDue = %v, want %s", got, want)
	}
}

// A database whose last gc is younger than the catch-up age is left to the
// window; marking one stale is what the catch-up takes.
func TestCatchUpGCOnlyTakesStaleDatabases(t *testing.T) {
	t.Parallel()
	d, f := catchUpGCDaemon(t)

	d.runScheduledMaintenance()
	if len(f.gcCalls) != 0 {
		t.Fatalf("gc ran with every database recently gc'd: %v", f.gcCalls)
	}

	// A week since the last gc is due in the window (the weekly trigger) and
	// not yet due to the catch-up: the age is what decides, so the same
	// database that the window would gc waits here.
	recordCatchUpGC(t, d, "gt", catchUpNow.Add(-7*24*time.Hour))
	d.runScheduledMaintenance()
	if len(f.gcCalls) != 0 {
		t.Fatalf("gc ran on a database inside the catch-up age: %v", f.gcCalls)
	}

	catchUpGCStale(t, d, "gt")
	d.runScheduledMaintenance()
	if got := strings.Join(f.gcCalls, ","); got != "gt" {
		t.Errorf("gc calls = %q, want gt alone", got)
	}
}

// A database created after the last nightly backup is in no backup: the
// catch-up skips it for this pass, logs it, and still gc's the databases the
// backup holds (gt-i95fv).
func TestCatchUpGCSkipsADatabaseTheBackupDoesNotHold(t *testing.T) {
	t.Parallel()
	d, f := catchUpGCDaemon(t)
	var buf bytes.Buffer
	d.logger = log.New(&buf, "", 0)
	// A database that appeared after this morning's backup: on disk, never
	// gc'd, in no backup at all.
	f.sizes["newdb"] = gcMeasure{633 * mib, 0}
	catchUpGCStale(t, d, "gt")

	d.runScheduledMaintenance()

	if got := strings.Join(f.gcCalls, ","); got != "gt" {
		t.Errorf("gc calls = %q, want gt alone: no backup holds newdb", got)
	}
	var skipped string
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.Contains(line, "catch-up gc skips") {
			skipped = line
		}
	}
	if !strings.HasSuffix(skipped, ": newdb") || !strings.Contains(skipped, "1 database(s)") {
		t.Errorf("skip line = %q, want it to name newdb alone", skipped)
	}
}

// Which due databases a catch-up gc may take: only the ones a backup younger
// than the catch-up age holds. A database in no backup at all is out, one only
// an older backup holds is out once that backup is past the age, and a listing
// that cannot be read or found leaves nothing (gt-i95fv).
func TestCatchUpGCBackedUp(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// commitBackup writes one complete night holding databases, as the nightly
	// backup leaves it on disk.
	commitBackup := func(databases []string, at time.Time) {
		t.Helper()
		if err := os.MkdirAll(doltbackup.PartialDir(root, at), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := doltbackup.Commit(root, doltbackup.Manifest{
			Started: at, Finished: at, Databases: databases,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// This morning's backup: gt, and not the database created after it.
	commitBackup([]string{"gt"}, catchUpNow.Add(-2*time.Hour))
	// A night past the catch-up age holds "old", but is too old to cover a gc.
	commitBackup([]string{"old"}, catchUpNow.Add(-maintenanceCatchUpAge-24*time.Hour))
	// A root holding a file where a backup root belongs: no listing can read it.
	unreadable := filepath.Join(t.TempDir(), "not-a-root")
	if err := os.WriteFile(unreadable, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		root     string
		due      []string
		ready    string
		unbacked string
	}{
		{"held by the fresh backup", root, []string{"gt"}, "gt", ""},
		{"in no backup", root, []string{"newdb"}, "", "newdb"},
		{"held only by a backup past the age", root, []string{"old"}, "", "old"},
		{"some held, some not", root, []string{"gt", "newdb"}, "gt", "newdb"},
		{"unreadable listing", unreadable, []string{"gt", "newdb"}, "", "gt,newdb"},
		{"missing root", filepath.Join(root, "gone"), []string{"gt"}, "", "gt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ready, unbacked := catchUpBackedUp(catchUpNow, tc.root, tc.due)
			if got := strings.Join(ready, ","); got != tc.ready {
				t.Errorf("ready = %q, want %q", got, tc.ready)
			}
			if got := strings.Join(unbacked, ","); got != tc.unbacked {
				t.Errorf("unbacked = %q, want %q", got, tc.unbacked)
			}
		})
	}
}

// The catch-up gc waits for the hard holds the window's cycle also waits for —
// a held gate slot, a landing pass, a held install lock — and for nothing else:
// soft work and a working polecat are no reason to defer a gc of seconds
// (gt-mdejo). A deferral is not recorded — the skipped-window streak counts
// windows.
func TestCatchUpGCWaitsForHardHoldsOnly(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		busy func(t *testing.T, d *Daemon)
		gc   bool
		want string
	}{
		{"gate slot held", func(_ *testing.T, d *Daemon) {
			d.maint.slotHolders = func(string) ([]string, error) { return []string{"gastown/landing"}, nil }
		}, false, "catch-up gc deferred: slot held by gastown/landing"},
		{"landing pass in flight", func(_ *testing.T, d *Daemon) {
			d.landingStates.setBead("gastown", "gt-a", catchUpNow)
		}, false, "catch-up gc deferred: daemon has work in flight (landing pass gt-a)"},
		{"install lock held", func(t *testing.T, d *Daemon) {
			holdInstallLock(t, writeInstallLock(t, d))
		}, false, "catch-up gc deferred: daemon has work in flight (the install lock"},
		{"polecat working", func(_ *testing.T, d *Daemon) {
			d.maint.workingPolecats = func(*Daemon) ([]string, error) { return []string{"gastown/furiosa"}, nil }
		}, true, ""},
		{"soft work in flight", func(_ *testing.T, d *Daemon) {
			d.scripts = newScriptRunner()
			d.scripts.tryStart("rebuild-gt")
			d.compactorDogMu.Lock()
			d.compactorDogRunning = true
			d.compactorDogMu.Unlock()
		}, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, f := catchUpGCDaemon(t)
			// The real guard, over the seams the case sets.
			d.maint.quiet = (*Daemon).maintenanceQuiet
			var buf bytes.Buffer
			d.logger = log.New(&buf, "", 0)
			catchUpGCStale(t, d, "gt")
			tc.busy(t, d)

			d.runScheduledMaintenance()

			if got := len(f.gcCalls) > 0; got != tc.gc {
				t.Fatalf("gc ran = %v, want %v (calls %v); log: %s", got, tc.gc, f.gcCalls, buf.String())
			}
			if !tc.gc {
				if !strings.Contains(buf.String(), tc.want) {
					t.Errorf("log = %q, want it to carry %q", buf.String(), tc.want)
				}
				st, err := loadMaintenanceGCState(d.config.TownRoot)
				if err != nil {
					t.Fatal(err)
				}
				if st.PendingDeferral != nil || st.ConsecutiveDeferredWindows != 0 || len(st.DeferralReasons) != 0 {
					t.Errorf("a catch-up deferral was recorded: %+v", st)
				}
			}
		})
	}
}

// A gc that fails escalates once, and the catch-up does not rerun it on every
// 5-minute tick: its own attempt timestamp bounds it to one per retry gap.
func TestCatchUpGCErrorEscalatesOnceAndIsThrottled(t *testing.T) {
	t.Parallel()
	d, f := catchUpGCDaemon(t)
	catchUpGCStale(t, d, "gt")
	f.gcErr["gt"] = errors.New("dolt_gc --full: connection refused")

	d.runScheduledMaintenance()
	if len(f.gcCalls) != 1 || len(f.escalations) != 1 {
		t.Fatalf("calls=%v escalations=%v, want one attempt and one escalation", f.gcCalls, f.escalations)
	}

	d.maint.now = func() time.Time { return catchUpNow.Add(5 * time.Minute) }
	d.runScheduledMaintenance()
	if len(f.gcCalls) != 1 || len(f.escalations) != 1 {
		t.Errorf("retried within the gap: calls=%v escalations=%v", f.gcCalls, f.escalations)
	}

	// Past the catch-up age the backup covers no database, so the tick takes no
	// backup: the reconciler's cycle takes the next one.
	d.maint.now = func() time.Time { return catchUpNow.Add(maintenanceCatchUpAge + time.Hour) }
	d.runScheduledMaintenance()
	if len(f.backupCalls) != 0 {
		t.Errorf("a tick past the catch-up age took a backup: %v", f.backupCalls)
	}
}

// A backup root the gc cannot read escalates once and is not retried within the
// retry gap: the gc cannot tell a backup covers it, so it runs no gc.
func TestCatchUpGCUnreadableBackupEscalatesOnceAndIsThrottled(t *testing.T) {
	t.Parallel()
	d, f := catchUpGCDaemon(t)
	catchUpGCStale(t, d, "gt")
	d.maint.backupRoot = func() (string, error) { return "", errors.New("permission denied") }

	d.maybeCatchUpGC(catchUpNow, false)
	if len(f.gcCalls) != 0 || len(f.escalations) != 1 {
		t.Fatalf("calls=%v escalations=%v, want no gc and one escalation", f.gcCalls, f.escalations)
	}

	d.maybeCatchUpGC(catchUpNow.Add(5*time.Minute), false)
	if len(f.escalations) != 1 {
		t.Errorf("retried within the gap: escalations=%v", f.escalations)
	}
}

// A catch-up whose cycle defers behind the guard — the town went busy between
// the check and the per-database call — is not throttled: the next tick gives
// it the town's next quiet moment. Only a cycle that ran out waits for the gap.
func TestCatchUpGCDeferralRetriesNextTick(t *testing.T) {
	t.Parallel()
	d, f := catchUpGCDaemon(t)
	catchUpGCStale(t, d, "gt")
	f.quietUntil = 1 // quiet for the check, busy for the cycle's re-check

	d.runScheduledMaintenance()
	if len(f.gcCalls) != 0 {
		t.Fatalf("gc ran while the town was busy: %v", f.gcCalls)
	}

	f.quietUntil = -1 // town goes quiet
	d.runScheduledMaintenance()
	if got := strings.Join(f.gcCalls, ","); got != "gt" {
		t.Errorf("after a deferral the next tick gc'd %q, want gt", got)
	}
}

// A state file the daemon cannot read is no basis for a gc: the catch-up
// cannot tell which databases are stale, so it runs none.
func TestCatchUpGCUnreadableStateRunsNoGC(t *testing.T) {
	t.Parallel()
	d, f := catchUpGCDaemon(t)
	catchUpGCStale(t, d, "gt")
	path := maintenanceGCStatePath(d.config.TownRoot)
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	d.runScheduledMaintenance()

	if len(f.gcCalls) != 0 {
		t.Errorf("gc ran on an unreadable state file: %v", f.gcCalls)
	}
}

// An empty object is as unreadable as a corrupt file: no gc (gt-u43s2r).
func TestCatchUpGCEmptyObjectStateRunsNoGC(t *testing.T) {
	t.Parallel()
	d, f := catchUpGCDaemon(t)
	catchUpGCStale(t, d, "gt")
	if err := os.WriteFile(maintenanceGCStatePath(d.config.TownRoot), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	d.runScheduledMaintenance()

	if len(f.gcCalls) != 0 {
		t.Errorf("gc ran on a state file holding {}: %v", f.gcCalls)
	}
}

// The gc never runs without a backup younger than the catch-up age: with none
// on disk, no gc runs.
func TestCatchUpGCSkipsWithoutAFreshBackup(t *testing.T) {
	t.Parallel()
	d, f := catchUpDaemon(t)
	f.backupErr["gt"] = errors.New("disk full")

	d.runScheduledMaintenance()

	if len(f.gcCalls) != 0 {
		t.Errorf("gc ran with no backup on disk: %v", f.gcCalls)
	}
}

// A gc cycle already in flight (a window run, another catch-up) owns the
// databases; the catch-up stands down and takes its turn once it is clear.
func TestCatchUpGCSkipsWhileAGCCycleIsRunning(t *testing.T) {
	t.Parallel()
	d, f := catchUpGCDaemon(t)
	catchUpGCStale(t, d, "gt")
	d.maintenanceGCRunning.Store(true)

	d.runScheduledMaintenance()
	if len(f.gcCalls) != 0 {
		t.Fatalf("a second cycle started while one was running: %v", f.gcCalls)
	}

	d.maintenanceGCRunning.Store(false)
	d.runScheduledMaintenance()
	if got := strings.Join(f.gcCalls, ","); got != "gt" {
		t.Errorf("gc calls = %q, want gt once the cycle is clear", got)
	}
}

// An externally managed server, or one off this host, has a data dir this host
// cannot measure: no catch-up gc.
func TestCatchUpGCSkipsWithAnExternalServer(t *testing.T) {
	t.Parallel()
	d, f := catchUpGCDaemon(t)
	catchUpGCStale(t, d, "gt")
	d.maint.gcExternal = func(*Daemon) (bool, string) { return true, "Dolt server is externally managed" }

	d.runScheduledMaintenance()

	if len(f.gcCalls) != 0 {
		t.Errorf("gc ran against an external server: %v", f.gcCalls)
	}
}

// An external server is asked at most once per catch-up retry gap while it has
// nothing for the gc: a listing that finds nothing due, finds no database or
// fails starts the gap. A database that goes stale inside it waits for the gap
// to pass (gt-05bwxa).
func TestCatchUpGCExternalListingWaitsOutTheGap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		dbs  []string // what the server serves on the first tick
		err  error    // the server's answer on the first tick
	}{
		{name: "nothing due", dbs: []string{"gt", "hq"}},
		{name: "no databases", dbs: nil},
		{name: "server fails", err: errors.New("dolt is not answering")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, f := catchUpGCDaemon(t)
			f.serverDBs, f.serverErr = tc.dbs, tc.err
			d.maint.gcExternal = func(*Daemon) (bool, string) { return true, "Dolt server is externally managed" }

			d.runScheduledMaintenance()

			catchUpGCStale(t, d, "gt")
			f.serverDBs, f.serverErr = []string{"gt", "hq"}, nil
			d.maint.now = func() time.Time { return catchUpNow.Add(5 * time.Minute) }
			d.runScheduledMaintenance()
			if len(f.gcCalls) != 0 {
				t.Fatalf("gc ran inside the retry gap: %v", f.gcCalls)
			}

			d.maint.now = func() time.Time { return catchUpNow.Add(maintenanceCatchUpRetry + time.Minute) }
			d.runScheduledMaintenance()
			if got := strings.Join(f.gcCalls, ","); got != "gt" {
				t.Errorf("gc calls after the gap = %q, want gt", got)
			}
		})
	}
}

// A due database the busy town defers is not held back by the gap: the server
// answered with it due, so the next tick, with the town quiet, runs the gc
// (gt-05bwxa).
func TestCatchUpGCExternalDeferralRetriesNextTick(t *testing.T) {
	t.Parallel()
	d, f := catchUpGCDaemon(t)
	f.serverDBs = []string{"gt", "hq"}
	d.maint.gcExternal = func(*Daemon) (bool, string) { return true, "Dolt server is externally managed" }
	catchUpGCStale(t, d, "gt")
	f.quietUntil = 0 // busy for the check

	d.runScheduledMaintenance()
	if len(f.gcCalls) != 0 {
		t.Fatalf("gc ran while the town was busy: %v", f.gcCalls)
	}

	f.quietUntil = -1 // town goes quiet
	d.maint.now = func() time.Time { return catchUpNow.Add(5 * time.Minute) }
	d.runScheduledMaintenance()
	if got := strings.Join(f.gcCalls, ","); got != "gt" {
		t.Errorf("after a deferral the next tick gc'd %q, want gt", got)
	}
}

// A catch-up cycle cut off by the daemon's shutdown is not an attempt: it
// neither escalates nor starts the retry gap, so the next daemon's first tick
// gc's the database again.
func TestCatchUpGCInterruptedByShutdownIsNotThrottled(t *testing.T) {
	t.Parallel()
	d, f := catchUpGCDaemon(t)
	catchUpGCStale(t, d, "gt")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d.ctx = ctx
	d.maint.gcExec = func(ctx context.Context, _ *Daemon, db string) error {
		f.gcCalls = append(f.gcCalls, db)
		cancel() // shutdown() cancels d.ctx while the gc runs
		return ctx.Err()
	}

	d.runScheduledMaintenance()
	if len(f.gcCalls) != 1 || len(f.escalations) != 0 {
		t.Fatalf("calls=%v escalations=%v, want one attempt and no escalation", f.gcCalls, f.escalations)
	}
	if at := d.catchUpGCAttemptAt.Load(); at != 0 {
		t.Errorf("catchUpGCAttemptAt = %d, want 0: a shutdown is not an attempt", at)
	}

	// The next tick of a daemon that is running again, well inside the gap.
	d.ctx = context.Background()
	d.maint.now = func() time.Time { return catchUpNow.Add(5 * time.Minute) }
	d.maint.gcExec = func(_ context.Context, _ *Daemon, db string) error {
		f.gcCalls = append(f.gcCalls, db)
		return nil
	}
	d.runScheduledMaintenance()
	if len(f.gcCalls) != 2 {
		t.Errorf("gc calls = %v, want a second attempt on the next tick", f.gcCalls)
	}
}
