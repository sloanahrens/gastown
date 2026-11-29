package daemon

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jonboulle/clockwork"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/doltbackup"
	"github.com/steveyegge/gastown/internal/doltsquash"
	"github.com/steveyegge/gastown/internal/lock"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

// squashTestNow is the fixed clock every squash test runs on.
var squashTestNow = time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)

// squashEnabled is a squash block enabled for the gt database with the
// defaults otherwise.
func squashEnabled() *agentconfig.SquashConfig {
	return &agentconfig.SquashConfig{Enabled: true, Databases: []string{"gt"}}
}

// squashTickDaemon is a daemon whose scheduled_maintenance tick reaches the
// daily squash check: the patrol is on, no window is configured (so the tick
// stops after the checks that ride every tick), the dispatched work runs
// inline so a test's assertions never race it, and the check's Dolt reads go to
// a fake driver.
func squashTickDaemon(t *testing.T, squash *agentconfig.SquashConfig) (*Daemon, *squashFakeServer, *[]string, *bytes.Buffer) {
	t.Helper()
	server := &squashFakeServer{count: "15000"}
	var escalations []string
	logs := &bytes.Buffer{}
	d := &Daemon{
		logger:   log.New(logs, "", 0),
		config:   &Config{TownRoot: t.TempDir()},
		notifier: notifyfake.New(),
		patrolConfig: &DaemonPatrolConfig{
			Type: "daemon-patrol-config", Version: 1,
			Patrols: &PatrolsConfig{ScheduledMaintenance: &ScheduledMaintenanceConfig{
				Enabled: true,
				Squash:  squash,
			}},
		},
	}
	backupRoot := t.TempDir()
	d.maint.now = func() time.Time { return squashTestNow }
	d.maint.dispatch = func(fn func()) { fn() }
	d.maint.escalate = func(_ *Daemon, source, message string) {
		escalations = append(escalations, source+"|"+message)
	}
	d.maint.backupRoot = func() (string, error) { return backupRoot, nil }
	d.maint.squashOpenDB = func(string) (*sql.DB, error) {
		return sql.OpenDB(squashFakeConnector{server: server}), nil
	}
	// The check calls the recovery seam for every database (gt-ngculo). These
	// tests count the check's own reads and its run, so the seam finds nothing to
	// recover and sends no statement; the recovery tests set their own.
	d.maint.squashRecover = func(context.Context, *Daemon, string, time.Time, *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
		return nil, nil
	}
	return d, server, &escalations, logs
}

// squashDoltName matches a dolt function or table name a statement names, so
// the classifier can tell the ones a read may use from the ones that write.
var squashDoltName = regexp.MustCompile(`(?i)\bdolt_[a-z0-9_]+`)

// squashDestructiveSent reports whether the server was sent a statement that is
// not a read. A refused, untakeable or held run may add harmless reads, so the
// tests assert this instead of an exact count. The check is a default-deny
// allowlist: a read opens with SELECT or SHOW as a whole word, holds no
// semicolon except one at its very end, and a SELECT names only the dolt
// functions the squash reads with. Dolt exposes DOLT_GC, DOLT_RESET and
// DOLT_BRANCH as SELECT-callable functions as well as procedures, so the
// function name decides, not the word the statement opens with.
func squashDestructiveSent(queries []string) bool {
	for _, q := range queries {
		if !squashQueryIsRead(q) {
			return true
		}
	}
	return false
}

// squashQueryIsRead judges one query as one statement: a query holding more
// than one statement is never a read.
func squashQueryIsRead(query string) bool {
	statement := strings.TrimSpace(query)
	if strings.HasSuffix(statement, ";") {
		statement = strings.TrimSpace(strings.TrimSuffix(statement, ";"))
	}
	if statement == "" {
		return true
	}
	opening := strings.ToUpper(statement)
	selecting := strings.HasPrefix(opening, "SELECT ")
	if !selecting && !strings.HasPrefix(opening, "SHOW ") {
		return false
	}
	if strings.Contains(statement, ";") {
		return false
	}
	if selecting {
		for _, name := range squashDoltName.FindAllString(statement, -1) {
			if !squashReadDoltName(name) {
				return false
			}
		}
	}
	return true
}

// squashReadDoltName reports whether name is a dolt function or system table
// the squash reads with; every other dolt_ name is a procedure or table that
// writes.
func squashReadDoltName(name string) bool {
	switch strings.ToLower(name) {
	case "dolt_hashof", "dolt_hashof_table", "dolt_hashof_db",
		"dolt_log", "dolt_branches", "dolt_ignore", "dolt_rebase":
		return true
	}
	return false
}

// squashBackupRoot is the daemon's backup root, failing the test when the seam
// cannot name one.
func squashBackupRoot(t *testing.T, d *Daemon) string {
	t.Helper()
	root, err := d.maint.backupRoot()
	if err != nil {
		t.Fatalf("backup root: %v", err)
	}
	return root
}

// writeSquashBackup writes a complete backup night holding gt under root: its
// manifest finished at finished, and its gt directory holding size bytes.
func writeSquashBackup(t *testing.T, root string, started, finished time.Time, size int) {
	t.Helper()
	writeSquashBackupFor(t, root, []string{"gt"}, started, finished, size)
}

// writeSquashBackupFor is writeSquashBackup for a night holding every database
// in dbs, each with its own directory of size bytes.
func writeSquashBackupFor(t *testing.T, root string, dbs []string, started, finished time.Time, size int) {
	t.Helper()
	dir := doltbackup.Dir(root, finished)
	for _, db := range dbs {
		if err := os.MkdirAll(filepath.Join(dir, db), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, db, "data"), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(doltbackup.Manifest{
		Started: started, Finished: finished, Databases: dbs, Method: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, doltbackup.ManifestName), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSquashCheckQuietDayDoesNothingAndLogsWhy is the bead's first box: a day
// with nothing over its threshold reads the numbers, logs why nothing is to be
// squashed, and sends no statement but a read.
func TestSquashCheckQuietDayDoesNothingAndLogsWhy(t *testing.T) {
	t.Parallel()
	d, server, escalations, logs := squashTickDaemon(t, squashEnabled())
	root := squashBackupRoot(t, d)
	// A backup a night keeps: under the default 5 GiB, minutes not hours.
	writeSquashBackup(t, root, squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)

	d.runScheduledMaintenance()

	got := logs.String()
	if !strings.Contains(got, "squash: due — no last-run record") {
		t.Errorf("the tick did not say the check was due: %q", got)
	}
	if !strings.Contains(got, "squash: gt: no threshold tripped") {
		t.Errorf("the quiet day's reason is missing: %q", got)
	}
	if !strings.Contains(got, "backup 1.0MiB in 7s, 6h0m0s old; query p95 0s; main commits 15000") {
		t.Errorf("the readings are missing from the log: %q", got)
	}
	if len(*escalations) != 0 {
		t.Errorf("a quiet day escalated: %v", *escalations)
	}
	if d.squashCheckRunning.Load() {
		t.Error("the check left its running guard set")
	}
	if d.squashCheckRun.last().IsZero() {
		t.Error("the check did not record its completion")
	}
	if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter+time.Minute), squashCheckInterval); due.due {
		t.Error("a decided check was due again after the retry delay: it must keep the daily gate")
	}
	// 20 latency reads and one commit count, all reads: nothing is squashed
	// until D9b wires the run.
	if len(server.queries) != squashP95Rounds+1 {
		t.Errorf("the check sent %d statements, want %d", len(server.queries), squashP95Rounds+1)
	}
	for _, q := range server.queries {
		if !strings.HasPrefix(q, "SELECT") {
			t.Errorf("the check sent a statement that is not a read: %q", q)
		}
	}
}

// TestSquashCheckStepNotBuiltWhenOff is the bead's second box, driven through
// the tick where the guarantee has to hold: a block that is absent or off
// builds no step, opens no connection and logs nothing.
func TestSquashCheckStepNotBuiltWhenOff(t *testing.T) {
	t.Parallel()
	cases := map[string]*agentconfig.SquashConfig{
		"no block":      nil,
		"enabled false": {Enabled: false, Databases: []string{"gt"}},
	}
	for name, squash := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, server, _, logs := squashTickDaemon(t, squash)
			d.maint.squashOpenDB = func(string) (*sql.DB, error) {
				t.Error("the check opened a connection with the block off")
				return nil, errors.New("no server")
			}

			step, err := d.squashStep()
			if err != nil || step != nil {
				t.Fatalf("squashStep() = (%v, %v) with the block off, want (nil, nil)", step, err)
			}
			d.runScheduledMaintenance()

			if strings.Contains(logs.String(), "squash:") {
				t.Errorf("the tick logged about a block that is off: %q", logs.String())
			}
			if len(server.queries) != 0 {
				t.Errorf("the tick read from Dolt with the block off: %v", server.queries)
			}
		})
	}
}

// TestSquashCheckRefusesABlockOutOfBounds: an enabled block with a value past
// its bound builds no step, and the error names the daemon.json key.
func TestSquashCheckRefusesABlockOutOfBounds(t *testing.T) {
	t.Parallel()
	keepDays := 400
	d, server, _, logs := squashTickDaemon(t, &agentconfig.SquashConfig{
		Enabled: true, Databases: []string{"gt"}, KeepDays: &keepDays,
	})

	d.runScheduledMaintenance()

	got := logs.String()
	if !strings.Contains(got, "squash: WARNING: patrols.scheduled_maintenance.squash.keep_days") {
		t.Errorf("the refusal did not name the key: %q", got)
	}
	if len(server.queries) != 0 {
		t.Errorf("a refused block still read from Dolt: %v", server.queries)
	}
}

// TestSquashCheckRunsAnywayOnACorruptLastRun: a last-run record that cannot be
// parsed runs the check and says so, because reading broken state as "not due"
// is the starvation the daily gate must not hide (gt-ima2).
func TestSquashCheckRunsAnywayOnACorruptLastRun(t *testing.T) {
	t.Parallel()
	d, server, _, logs := squashTickDaemon(t, squashEnabled())
	root := squashBackupRoot(t, d)
	writeSquashBackup(t, root, squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	path := patrolLastRunPath(d.config.TownRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	d.runScheduledMaintenance()

	got := logs.String()
	if !strings.Contains(got, "squash: WARNING: last-run state unreadable") {
		t.Errorf("a corrupt last-run record was not reported: %q", got)
	}
	if !strings.Contains(got, "squash: gt: no threshold tripped") {
		t.Errorf("a corrupt last-run record held the check back: %q", got)
	}
	if len(server.queries) == 0 {
		t.Error("a corrupt last-run record left the numbers unread")
	}
}

// TestSquashCheckSkipsWhileOneRuns: two checks cannot read and record at once.
func TestSquashCheckSkipsWhileOneRuns(t *testing.T) {
	t.Parallel()
	d, server, _, logs := squashTickDaemon(t, squashEnabled())
	d.squashCheckRunning.Store(true)
	defer d.squashCheckRunning.Store(false)

	d.runScheduledMaintenance()

	if !strings.Contains(logs.String(), "squash: previous check still running") {
		t.Errorf("the tick did not say a check was already running: %q", logs.String())
	}
	if len(server.queries) != 0 {
		t.Errorf("the skipped check read from Dolt: %v", server.queries)
	}
	if !d.squashCheckRun.last().IsZero() {
		t.Error("the skipped check recorded a completion")
	}
}

// TestSquashCheckGatedOnceADay: a check recorded an hour ago holds the next one
// off, so the numbers are read once a day, and the tick says nothing about a
// hold it sees on every pass.
func TestSquashCheckGatedOnceADay(t *testing.T) {
	t.Parallel()
	d, server, _, logs := squashTickDaemon(t, squashEnabled())
	if err := savePatrolLastRun(d.config.TownRoot, squashCheckPatrol, squashTestNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	d.runScheduledMaintenance()

	if strings.Contains(logs.String(), "squash:") {
		t.Errorf("a check inside its gate logged on every tick: %q", logs.String())
	}
	if len(server.queries) != 0 {
		t.Errorf("a check inside its gate read from Dolt: %v", server.queries)
	}
}

// TestSquashDecideRefusalLogsAWarning drives the engine's refusal: a keep
// window below one day is an error, not a verdict. The tick cannot reach it,
// because ParseSquash bounds keep_days first, so the test calls the check with
// a step built from settings the bounds would have refused.
func TestSquashDecideRefusalLogsAWarning(t *testing.T) {
	t.Parallel()
	d, _, _, logs := squashTickDaemon(t, squashEnabled())
	root := squashBackupRoot(t, d)
	writeSquashBackup(t, root, squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	step := &squashStep{settings: &agentconfig.SquashSettings{Databases: []string{"gt"}, KeepDays: 0}}

	d.runSquashCheck(step, squashTestNow)

	got := logs.String()
	if !strings.Contains(got, "squash: WARNING: gt: doltsquash: keep_days 0 is below 1") {
		t.Errorf("the refused decision did not log a WARNING: %q", got)
	}
	if strings.Contains(got, "no threshold tripped") {
		t.Errorf("the refused decision logged a verdict: %q", got)
	}
}

// TestSquashCheckFutureLastRunRaisesAlert is the bead's box: a database whose
// recorded last run lies ahead of the check's clock cannot have its gate judged
// by any number of retries, so the check logs its warning and raises one alert
// under that database's own key, with the message naming only the database, and
// starts no run. Deleting the alert call leaves no open escalation, so the row
// fails without it (gt-uia6nj).
func TestSquashCheckFutureLastRunRaisesAlert(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	calls := 0
	scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
	// The run record the check's gate reads is two days after its clock: past
	// the skew Decide allows, so the gate cannot be judged.
	if _, err := updateMaintenanceGCState(d.config.TownRoot, squashTestNow, func(st *maintenanceGCState) {
		st.Squash["gt"] = squashRunRecord{LastRun: squashTestNow.Add(48 * time.Hour), Outcome: squashOutcomeCompleted}
	}); err != nil {
		t.Fatalf("writing the future last run: %v", err)
	}

	d.runScheduledMaintenance()

	if calls != 0 {
		t.Errorf("a future last run started %d runs, want 0", calls)
	}
	got := logs.String()
	if !strings.Contains(got, "squash: WARNING: gt: doltsquash: the last run is in the future") {
		t.Errorf("the refused decision did not log a WARNING: %q", got)
	}
	const key = "squash:last-run-future:gt"
	rec := d.notify().(*notifyfake.Recorder)
	open := rec.OpenEscalations(key)
	if len(open) != 1 {
		t.Fatalf("a future last run left %d open %q alerts, want 1: %+v", len(open), key, rec.Escalations())
	}
	if want := "the squash check cannot judge the gate of gt: its last run is recorded ahead of the clock"; open[0].Reason != want {
		t.Errorf("alert reason = %q, want %q", open[0].Reason, want)
	}
}

// TestSquashCheckFutureLastRunKeepsOneAlert is this bead's box: gt's refusal
// ends at gt, so the database after it is decided and runs on that check, and
// the next day's check does the same. Both checks raise gt's alert and both
// carry the same per-database key, so one alert stands open. Making the
// ErrLastRunInFuture branch return instead of continue stops the check at gt,
// so hq is never decided or run and the calls count and its due lines fall to
// zero, which fails this row (gt-n6ynqv).
func TestSquashCheckFutureLastRunKeepsOneAlert(t *testing.T) {
	t.Parallel()
	small := int64(100)
	d, _, _, logs := squashTickDaemon(t, &agentconfig.SquashConfig{
		Enabled: true, Databases: []string{"gt", "hq"}, TriggerBackupBytes: &small,
	})
	d.clock = clockwork.NewFakeClockAt(squashTestNow)
	// Both databases' archives cover the cut, so the healthy database reaches
	// its run rather than waiting on an archive pass.
	for _, db := range []string{"gt", "hq"} {
		if err := recordArchiveWatermark(d.config.TownRoot, db, ArchiveWatermark{Date: squashTestNow.Add(-time.Hour), Hashes: []string{"seed"}}, squashTestNow); err != nil {
			t.Fatalf("seeding the archive's through-date for %s: %v", db, err)
		}
	}
	root := squashBackupRoot(t, d)
	writeSquashBackupFor(t, root, []string{"gt", "hq"}, squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	calls := 0
	scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
	// The run record the check's gate reads is two days after its clock: past
	// the skew Decide allows, so gt's gate cannot be judged on either check.
	if _, err := updateMaintenanceGCState(d.config.TownRoot, squashTestNow, func(st *maintenanceGCState) {
		st.Squash["gt"] = squashRunRecord{LastRun: squashTestNow.Add(48 * time.Hour), Outcome: squashOutcomeCompleted}
	}); err != nil {
		t.Fatalf("writing the future last run: %v", err)
	}
	step, err := d.squashStep()
	if err != nil || step == nil {
		t.Fatalf("the squash step did not build: step=%v err=%v", step, err)
	}
	const key = "squash:last-run-future:gt"
	rec := d.notify().(*notifyfake.Recorder)

	d.runSquashCheck(step, squashTestNow)
	// The next day's check runs after that night's backup, so hq's backup is
	// fresh and the 24-hour gate its first run set has passed.
	writeSquashBackupFor(t, root, []string{"gt", "hq"}, squashTestNow.Add(18*time.Hour), squashTestNow.Add(18*time.Hour+7*time.Second), 1<<20)
	d.runSquashCheck(step, squashTestNow.Add(24*time.Hour))

	if calls != 2 {
		t.Errorf("the check started %d runs for hq over two checks, want 2", calls)
	}
	open := rec.OpenEscalations(key)
	if len(open) != 1 {
		t.Fatalf("two checks left %d open %q alerts, want 1: %+v", len(open), key, rec.Escalations())
	}
	if open[0].Occurrences != 2 {
		t.Errorf("the future last run raised %d alerts over two checks, want 2: %+v", open[0].Occurrences, open[0])
	}
	if want := "the squash check cannot judge the gate of gt: its last run is recorded ahead of the clock"; open[0].Reason != want {
		t.Errorf("alert reason = %q, want %q", open[0].Reason, want)
	}
	got := logs.String()
	if n := strings.Count(got, "squash: hq: due: backup bytes over the limit"); n != 2 {
		t.Errorf("hq was decided due %d times over two checks, want 2: %q", n, got)
	}
	if n := strings.Count(got, "squash: hq: the run finished"); n != 2 {
		t.Errorf("hq ran %d times over two checks, want 2: %q", n, got)
	}
}

// TestSquashCheckClearsARepairedLastRunAlert is the bead's box: a database whose
// last run lay ahead of the clock has its alert raised, and once the record is
// repaired the next check gets an answer from Decide, so the alert clears on
// that check. Removing the clear leaves the first alert open, so the row fails
// without it (gt-pjfwt9).
func TestSquashCheckClearsARepairedLastRunAlert(t *testing.T) {
	t.Parallel()
	d, _, _ := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	calls := 0
	scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
	setLastRun := func(at time.Time) {
		if _, err := updateMaintenanceGCState(d.config.TownRoot, squashTestNow, func(st *maintenanceGCState) {
			st.Squash["gt"] = squashRunRecord{LastRun: at, Outcome: squashOutcomeCompleted}
		}); err != nil {
			t.Fatalf("writing the gt last run: %v", err)
		}
	}
	step, err := d.squashStep()
	if err != nil || step == nil {
		t.Fatalf("the squash step did not build: step=%v err=%v", step, err)
	}
	const key = "squash:last-run-future:gt"
	rec := d.notify().(*notifyfake.Recorder)

	setLastRun(squashTestNow.Add(48 * time.Hour))
	d.runSquashCheck(step, squashTestNow)
	if open := rec.OpenEscalations(key); len(open) != 1 {
		t.Fatalf("a future last run left %d open %q alerts before the repair, want 1: %+v", len(open), key, rec.Escalations())
	}

	setLastRun(squashTestNow.Add(-time.Hour))
	d.runSquashCheck(step, squashTestNow)
	if open := rec.OpenEscalations(key); len(open) != 0 {
		t.Errorf("a repaired last run left %d open %q alerts, want 0: %+v", len(open), key, open)
	}
}

// TestSquashCheckKeepsAStillFutureLastRunAlert is the bead's box: a last run
// still ahead of the clock on the second check is refused the same way, so the
// check raises the alert again and leaves it open rather than judging it away.
// A clear that fires on every check closes it on the second one, so the row
// fails without the err==nil guard around the clear (gt-flbhyo).
func TestSquashCheckKeepsAStillFutureLastRunAlert(t *testing.T) {
	t.Parallel()
	d, _, _ := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	calls := 0
	scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
	if _, err := updateMaintenanceGCState(d.config.TownRoot, squashTestNow, func(st *maintenanceGCState) {
		st.Squash["gt"] = squashRunRecord{LastRun: squashTestNow.Add(48 * time.Hour), Outcome: squashOutcomeCompleted}
	}); err != nil {
		t.Fatalf("writing the future last run: %v", err)
	}
	step, err := d.squashStep()
	if err != nil || step == nil {
		t.Fatalf("the squash step did not build: step=%v err=%v", step, err)
	}
	const key = "squash:last-run-future:gt"
	rec := d.notify().(*notifyfake.Recorder)

	d.runSquashCheck(step, squashTestNow)
	if open := rec.OpenEscalations(key); len(open) != 1 {
		t.Fatalf("a future last run left %d open %q alerts before the second check, want 1: %+v", len(open), key, rec.Escalations())
	}

	d.runSquashCheck(step, squashTestNow)
	open := rec.OpenEscalations(key)
	if len(open) != 1 {
		t.Fatalf("a still-future last run left %d open %q alerts after the second check, want 1: %+v", len(open), key, rec.Escalations())
	}
	if open[0].Occurrences != 2 {
		t.Errorf("the second check did not raise the alert again: occurrences = %d, want 2", open[0].Occurrences)
	}
	if calls != 0 {
		t.Errorf("a still-future last run started %d runs, want 0", calls)
	}
}

// TestSquashCheckNonFutureRefusalKeepsTheFutureAlert drives the other branch the
// clear must not take: a Decide refusal that is not ErrLastRunInFuture (a keep
// window out of bounds) did not judge the database's gate, so the future-run
// alert stays open. Clearing on any refusal would close it while the recorded
// last run is still ahead of the clock, so the row fails without the err==nil
// guard (gt-pjfwt9).
func TestSquashCheckNonFutureRefusalKeepsTheFutureAlert(t *testing.T) {
	t.Parallel()
	d, _, _ := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	calls := 0
	scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
	if _, err := updateMaintenanceGCState(d.config.TownRoot, squashTestNow, func(st *maintenanceGCState) {
		st.Squash["gt"] = squashRunRecord{LastRun: squashTestNow.Add(48 * time.Hour), Outcome: squashOutcomeCompleted}
	}); err != nil {
		t.Fatalf("writing the future last run: %v", err)
	}
	step, err := d.squashStep()
	if err != nil || step == nil {
		t.Fatalf("the squash step did not build: step=%v err=%v", step, err)
	}
	const key = "squash:last-run-future:gt"
	rec := d.notify().(*notifyfake.Recorder)

	d.runSquashCheck(step, squashTestNow)
	if open := rec.OpenEscalations(key); len(open) != 1 {
		t.Fatalf("the future last run left %d open %q alerts, want 1: %+v", len(open), key, rec.Escalations())
	}

	// The tick cannot reach this refusal, because ParseSquash bounds keep_days
	// first, so the test calls the check with settings the bounds would refuse.
	refusing := &squashStep{settings: &agentconfig.SquashSettings{Databases: []string{"gt"}, KeepDays: 0}}
	d.runSquashCheck(refusing, squashTestNow)
	if open := rec.OpenEscalations(key); len(open) != 1 {
		t.Errorf("a non-future Decide refusal left %d open %q alerts, want the 1 it raised: %+v", len(open), key, rec.Escalations())
	}
}

// TestSquashP95IsNearestRank pins the rank the p95 reads: ceil(95% of N) from
// the bottom, so the nineteenth of twenty samples is the p95, not the twentieth.
// The samples are given slowest first, so the sort is what puts them in rank.
func TestSquashP95IsNearestRank(t *testing.T) {
	t.Parallel()
	descending := func(n int) []time.Duration {
		out := make([]time.Duration, n)
		for i := range out {
			out[i] = time.Duration(n-i) * time.Millisecond
		}
		return out
	}
	cases := map[string]struct {
		samples []time.Duration
		want    time.Duration
	}{
		"one sample":         {descending(1), time.Millisecond},
		"ten samples":        {descending(10), 10 * time.Millisecond},
		"twenty samples":     {descending(20), 19 * time.Millisecond},
		"twenty-one samples": {descending(21), 20 * time.Millisecond},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := squashP95(tc.samples); got != tc.want {
				t.Errorf("squashP95 = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSquashMarkerTrippedCheckRunsTheDatabase: a reading over its threshold logs
// the trigger and the cut, then hands the database to the engine, which holds
// the town's run marker for the run. The run's failure is reported rather than
// read as a day's work done, and the check is due again after the retry delay
// rather than setting the daily gate.
func TestSquashMarkerTrippedCheckRunsTheDatabase(t *testing.T) {
	t.Parallel()
	bigger := int64(100)
	d, server, _, logs := squashTickDaemon(t, &agentconfig.SquashConfig{
		Enabled: true, Databases: []string{"gt"}, TriggerBackupBytes: &bigger,
	})
	// The engine times each step on d.clk(); pin it so the run never reads the
	// wall clock.
	d.clock = clockwork.NewFakeClockAt(squashTestNow)
	root := squashBackupRoot(t, d)
	writeSquashBackup(t, root, squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	seedSquashArchiveThrough(t, d, squashTestNow.Add(-time.Hour))

	d.runScheduledMaintenance()

	got := logs.String()
	if !strings.Contains(got, "squash: gt: due: backup bytes over the limit, cut 2026-11-09T12:00:00Z") {
		t.Errorf("the tripped reason or its cut is missing: %q", got)
	}
	if !strings.Contains(got, "squash: WARNING: gt: the run failed: doltsquash: reading the branches a dead run may have left") {
		t.Errorf("the due database was not run, or its failure was not reported: %q", got)
	}
	// Recovery runs before any step that writes, so a run that failed in it
	// sent no statement that is not a read; one would mean a write came first.
	if squashDestructiveSent(server.queries) {
		t.Errorf("the run sent a statement that is not a read before its catalog read: %v", server.queries)
	}
	if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter-time.Minute), squashCheckInterval); due.due {
		t.Error("a failed run was due again before the retry delay")
	}
	if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter+time.Minute), squashCheckInterval); !due.due {
		t.Error("a failed run was not due again after the retry delay: it set the daily gate")
	}
}

// squashDueDaemon is a daemon the next tick finds due: the backup-bytes trigger
// sits below the 1 MiB backup the caller writes. Its history archive records
// cover the cut, as the design's step 2 requires before a run, so the tests that
// drive the run, the marker and the record reach them; the archive's own step
// has its tests beside them and resets this record where it needs it behind.
func squashDueDaemon(t *testing.T) (*Daemon, *squashFakeServer, *bytes.Buffer) {
	t.Helper()
	small := int64(100)
	d, server, _, logs := squashTickDaemon(t, &agentconfig.SquashConfig{
		Enabled: true, Databases: []string{"gt"}, TriggerBackupBytes: &small,
	})
	// The engine times each step on d.clk(), so a daemon these tests drive a
	// run on pins the clock. The shared helper leaves it real: the tests that
	// never reach the engine do not read it.
	d.clock = clockwork.NewFakeClockAt(squashTestNow)
	seedSquashArchiveThrough(t, d, squashTestNow.Add(-time.Hour))
	return d, server, logs
}

// seedSquashArchiveThrough records gt's history archive as through at. A zero
// time writes an empty watermark, which puts the archive behind every cut.
func seedSquashArchiveThrough(t *testing.T, d *Daemon, at time.Time) {
	t.Helper()
	wm := ArchiveWatermark{}
	if !at.IsZero() {
		wm = ArchiveWatermark{Date: at, Hashes: []string{"seed"}}
	}
	if err := recordArchiveWatermark(d.config.TownRoot, "gt", wm, squashTestNow); err != nil {
		t.Fatalf("seeding the archive's through-date: %v", err)
	}
}

// TestSquashMarkerRefusesASecondDaemon is the bead's first box: another
// daemon's run holds the town's marker, so this daemon's due run is refused
// with doltsquash.ErrRunMarkerHeld, sends no statement of its own, and is due
// again after the retry delay rather than for a day.
func TestSquashMarkerRefusesASecondDaemon(t *testing.T) {
	t.Parallel()
	d, server, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	path := squashMarkerPath(d.config.TownRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	// The other daemon's flock is a second open of the same file, which
	// conflicts with this process's own the way a second process's does.
	release, ok, err := lock.FlockTryAcquire(path)
	if err != nil {
		t.Fatalf("taking the other daemon's marker: %v", err)
	}
	if !ok {
		t.Fatal("the other daemon's marker was not free to take")
	}
	defer release()

	d.runScheduledMaintenance()

	got := logs.String()
	if !strings.Contains(got, "squash: gt: another daemon holds the run marker — skipping this check") {
		t.Errorf("the second daemon did not skip: %q", got)
	}
	if strings.Contains(got, "the run failed") || strings.Contains(got, "reading the branches") {
		t.Errorf("a refused run sent statements of its own: %q", got)
	}
	if squashDestructiveSent(server.queries) {
		t.Errorf("a refused run sent a statement that is not a read: %q", server.queries)
	}
	if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter+time.Minute), squashCheckInterval); !due.due {
		t.Error("a run refused by the marker set the daily gate: the check is not due again after the retry delay")
	}
}

// TestSquashMarkerUnavailableIsNotARun is the bead's second box: a marker that
// cannot be taken is its own error, not doltsquash.ErrRunMarkerHeld and not a
// run. The lock path here is a directory, which cannot be opened for locking,
// so the daemon cannot tell whether a run holds it.
func TestSquashMarkerUnavailableIsNotARun(t *testing.T) {
	t.Parallel()
	d, server, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	if err := os.MkdirAll(squashMarkerPath(d.config.TownRoot), 0o755); err != nil {
		t.Fatal(err)
	}

	d.runScheduledMaintenance()

	got := logs.String()
	if !strings.Contains(got, "squash: WARNING: gt: doltsquash: the run marker: squash: the run marker cannot be taken:") {
		t.Errorf("a lock failure was not reported as its own error: %q", got)
	}
	if !strings.Contains(got, "the run did not start") {
		t.Errorf("the step did not say the run was not a run: %q", got)
	}
	if strings.Contains(got, "another daemon holds the run marker") {
		t.Errorf("a lock failure was read as another holder: %q", got)
	}
	if strings.Contains(got, "reading the branches") {
		t.Errorf("an untakeable marker still ran the engine: %q", got)
	}
	if squashDestructiveSent(server.queries) {
		t.Errorf("an untakeable marker sent a statement that is not a read: %q", server.queries)
	}
	if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter+time.Minute), squashCheckInterval); !due.due {
		t.Error("a run that could not take its marker set the daily gate")
	}
}

// TestSquashMarkerReleasedWhenTheRunEnds is the bead's third box: the run that
// took the marker gives it back when it ends, so the next check can take it.
// The fake stops the run at its first branch read; doltsquash.Run releases the
// marker on that way out too.
func TestSquashMarkerReleasedWhenTheRunEnds(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)

	d.runScheduledMaintenance()

	if !strings.Contains(logs.String(), "reading the branches a dead run may have left") {
		t.Fatalf("the run did not start, so there is no run end to test: %q", logs.String())
	}
	release, ok, err := lock.FlockTryAcquire(squashMarkerPath(d.config.TownRoot))
	if err != nil {
		t.Fatalf("taking the marker after the run: %v", err)
	}
	if !ok {
		t.Fatal("the run ended without releasing the marker")
	}
	release()
}

// TestSquashMarkerRefusesASecondHold: one marker value holds one flock, so a
// second Hold is the unavailable error rather than a second hold of the same
// lock.
func TestSquashMarkerRefusesASecondHold(t *testing.T) {
	t.Parallel()
	m := &squashMarker{path: filepath.Join(t.TempDir(), "daemon", squashRunMarkerFile)}
	if err := m.Hold(); err != nil {
		t.Fatalf("first Hold: %v", err)
	}
	defer m.Release()

	err := m.Hold()
	if !errors.Is(err, errSquashMarkerUnavailable) {
		t.Errorf("second Hold = %v, want errSquashMarkerUnavailable", err)
	}
	if errors.Is(err, doltsquash.ErrRunMarkerHeld) {
		t.Errorf("second Hold = %v, want an error that is not ErrRunMarkerHeld", err)
	}
}

// TestSquashMarkerRefusesAnUncreatableDirectory: the marker's directory cannot
// be created (its parent is a file), so Hold has no file to lock and reports
// the unavailable error rather than a run.
func TestSquashMarkerRefusesAnUncreatableDirectory(t *testing.T) {
	t.Parallel()
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := &squashMarker{path: filepath.Join(blocker, "daemon", squashRunMarkerFile)}

	err := m.Hold()
	if !errors.Is(err, errSquashMarkerUnavailable) {
		t.Errorf("Hold = %v, want errSquashMarkerUnavailable", err)
	}
}

// TestSquashMarkerRefusesAnUnopenedRunConnection: the run's own connection
// cannot be opened, which is the run failing before it sends a statement, not
// a marker refusal.
func TestSquashMarkerRefusesAnUnopenedRunConnection(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	open := d.maint.squashOpenDB
	opens := 0
	d.maint.squashOpenDB = func(dsn string) (*sql.DB, error) {
		opens++
		if opens > 1 {
			return nil, errors.New("bad dsn")
		}
		return open(dsn)
	}

	d.runScheduledMaintenance()

	got := logs.String()
	if !strings.Contains(got, "squash: WARNING: gt: the run failed: squash: opening the connection to gt: bad dsn") {
		t.Errorf("an unopened run connection was not reported as a run failure: %q", got)
	}
	if strings.Contains(got, "another daemon holds the run marker") || strings.Contains(got, "the run marker cannot be taken") {
		t.Errorf("an unopened connection was reported as a marker problem: %q", got)
	}
}

// TestSquashMarkerHoldsWithoutAFreshBackup: the design's first step runs only
// on a backup finished within 24 hours, so an older one holds the run and says
// why rather than squashing history the backup does not cover.
func TestSquashMarkerHoldsWithoutAFreshBackup(t *testing.T) {
	t.Parallel()
	d, server, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-30*time.Hour), squashTestNow.Add(-30*time.Hour+7*time.Second), 1<<20)

	d.runScheduledMaintenance()

	got := logs.String()
	if !strings.Contains(got, "squash: gt: holding: the last backup finished 30h0m0s ago, and a run needs one within 24h0m0s") {
		t.Errorf("a stale backup did not hold the run: %q", got)
	}
	if strings.Contains(got, "reading the branches") {
		t.Errorf("a run started on a stale backup: %q", got)
	}
	if squashDestructiveSent(server.queries) {
		t.Errorf("a held run sent a statement that is not a read: %q", server.queries)
	}
}

// withSquashArchive turns the daemon's history archive on at dir and serves its
// commit reads from commits, oldest first, truncated to limit the way the
// production read truncates to the batch bound. A limit of zero leaves the
// configured default bound and serves every commit. The events export serves
// nothing. It returns the commit fake, whose reads count, so a test can see
// whether the pass ran at all.
func withSquashArchive(t *testing.T, d *Daemon, dir string, commits []archiveCommit, limit int) *commitFake {
	t.Helper()
	d.patrolConfig.Patrols.ScheduledMaintenance.ArchiveDir = dir
	if limit > 0 {
		c := limit
		d.patrolConfig.Patrols.ScheduledMaintenance.ArchiveCommitLimit = &c
	}
	fake := &commitFake{commits: map[string][]archiveCommit{"gt": commits}}
	d.maint.archiveRead = func(ctx context.Context, dm *Daemon, db string, archived map[string]struct{}) ([]archiveCommit, error) {
		out, err := fake.read(ctx, dm, db, archived)
		if err != nil {
			return nil, err
		}
		if limit > 0 && len(out) > limit {
			out = out[:limit]
		}
		return out, nil
	}
	withEventsFake(d, nil, nil, nil)
	return fake
}

// TestSquashArchiveShortOfTheCutDefersTheRun is the bead's first box: the pass
// stops at its per-cycle batch bound with its through-date still behind the cut,
// so no run starts, no run is recorded, and the check keeps its daily gate — the
// run waits for the next day's check, which continues from the watermark the
// stopped pass recorded.
func TestSquashArchiveShortOfTheCutDefersTheRun(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	cut := squashTestNow.AddDate(0, 0, -7)
	commits := []archiveCommit{
		{Hash: "a1", Committer: "gastown/crew/overseer", Date: cut.Add(-3 * time.Hour), Message: "older"},
		{Hash: "a2", Committer: "gastown/crew/overseer", Date: cut.Add(-2 * time.Hour), Message: "older still"},
		{Hash: "a3", Committer: "gastown/crew/overseer", Date: cut.Add(-time.Hour), Message: "older too"},
	}
	seedSquashArchiveThrough(t, d, time.Time{})
	withSquashArchive(t, d, t.TempDir(), commits, 2)
	d.maint.archiveMaxBatches = 1

	d.runScheduledMaintenance()

	got := logs.String()
	want := "squash: gt: the run waits for the next day's check: the history archive is through " +
		commits[1].Date.UTC().Format(time.RFC3339) + ", short of the cut " + cut.UTC().Format(time.RFC3339)
	if !strings.Contains(got, want) {
		t.Errorf("the short archive was not deferred naming its through-date and the cut: %q", got)
	}
	if strings.Contains(got, "reading the branches") {
		t.Errorf("a run started on an archive short of the cut: %q", got)
	}
	st, err := loadMaintenanceGCState(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Squash["gt"].LastRun.IsZero() {
		t.Errorf("a deferred run recorded a run: %+v", st.Squash["gt"])
	}
	if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter+time.Minute), squashCheckInterval); due.due {
		t.Error("a deferred run made the check due again before the next day")
	}
}

// TestSquashArchiveBudgetShortOfTheCutDefersTheRun: the pass's commit export
// ends on its archive_budget with its through-date still behind the cut. A
// budget stop leaves the database possibly behind, so it does not cover the
// cut: no run starts, no run is recorded, and the check keeps its daily gate.
// The stop here is the budget's, not the per-cycle batch bound's (which stays at
// its default), so reading a spent budget as coverage is what this test holds.
func TestSquashArchiveBudgetShortOfTheCutDefersTheRun(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	cut := squashTestNow.AddDate(0, 0, -7)
	commits := []archiveCommit{
		{Hash: "f1", Committer: "gastown/crew/overseer", Date: cut.Add(-3 * time.Hour), Message: "older"},
		{Hash: "f2", Committer: "gastown/crew/overseer", Date: cut.Add(-2 * time.Hour), Message: "older still"},
		{Hash: "f3", Committer: "gastown/crew/overseer", Date: cut.Add(-time.Hour), Message: "older too"},
	}
	seedSquashArchiveThrough(t, d, time.Time{})
	d.patrolConfig.Patrols.ScheduledMaintenance.ArchiveBudget = "10m"
	// Every batch is full at this bound, so the export could keep going: only
	// the budget ends it.
	withSquashArchive(t, d, t.TempDir(), commits, 1)
	clock := squashTestNow
	d.maint.now = func() time.Time { return clock }
	read := d.maint.archiveRead
	d.maint.archiveRead = func(ctx context.Context, dm *Daemon, db string, archived map[string]struct{}) ([]archiveCommit, error) {
		out, err := read(ctx, dm, db, archived)
		// The first batch is full; the budget runs out before the next one.
		clock = squashTestNow.Add(11 * time.Minute)
		return out, err
	}

	d.runScheduledMaintenance()

	got := logs.String()
	if !strings.Contains(got, "scheduled_maintenance: archive gt dolt_log: stopped at the cycle's 10m0s archive_budget, still behind") {
		t.Errorf("the commit export did not stop on its budget: %q", got)
	}
	want := "squash: gt: the run waits for the next day's check: the history archive is through " +
		commits[0].Date.UTC().Format(time.RFC3339) + ", short of the cut " + cut.UTC().Format(time.RFC3339)
	if !strings.Contains(got, want) {
		t.Errorf("the budget-stopped archive was not deferred naming its through-date and the cut: %q", got)
	}
	if strings.Contains(got, "reading the branches") {
		t.Errorf("a run started on an archive that ran out of budget short of the cut: %q", got)
	}
	st, err := loadMaintenanceGCState(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Squash["gt"].LastRun.IsZero() {
		t.Errorf("a deferred run recorded a run: %+v", st.Squash["gt"])
	}
	if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter+time.Minute), squashCheckInterval); due.due {
		t.Error("a deferred run made the check due again before the next day")
	}
}

// TestSquashArchiveThroughDateAtTheCutStartsTheRun pins the pre-pass boundary:
// a recorded through-date covers the cut from the instant it is equal to it. At
// the cut the pass is skipped and the run starts; one nanosecond short the pass
// runs, ends at its bound with the date still short, and leaves the run
// waiting. Reading the cut as "after the cut" runs the pass for the first row
// (its zero reads fail), and reading a nanosecond short as covered starts the
// run for the second.
func TestSquashArchiveThroughDateAtTheCutStartsTheRun(t *testing.T) {
	t.Parallel()
	cut := squashTestNow.AddDate(0, 0, -7)
	cases := map[string]struct {
		through time.Time
		commits []archiveCommit
		runs    bool
	}{
		"exactly at the cut": {
			through: cut,
			runs:    true,
		},
		"one nanosecond short": {
			// A commit at the watermark's own date moves its hash set, so the
			// full batch is not a no-progress stop; the per-cycle bound then
			// ends the pass with the date a nanosecond short of the cut.
			through: cut.Add(-time.Nanosecond),
			commits: []archiveCommit{
				{Hash: "b1", Committer: "gastown/crew/overseer", Date: cut.Add(-time.Nanosecond), Message: "at the watermark"},
			},
			runs: false,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, logs := squashDueDaemon(t)
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			seedSquashArchiveThrough(t, d, tc.through)
			fake := withSquashArchive(t, d, t.TempDir(), tc.commits, 1)
			d.maint.archiveMaxBatches = 1
			var runs int
			scriptSquashRun(d, &runs, doltsquash.RunResult{}, nil)

			d.runScheduledMaintenance()

			got := logs.String()
			if tc.runs {
				if fake.reads != 0 {
					t.Errorf("the pass read dolt_log %d time(s) for an archive through the cut itself", fake.reads)
				}
				if runs != 1 {
					t.Errorf("the run started %d time(s) on an archive through the cut itself, want 1: %q", runs, got)
				}
				if !strings.Contains(got, "squash: gt: the history archive is through "+
					cut.UTC().Format(time.RFC3339)+", past the cut") {
					t.Errorf("the check did not say the archive at the cut covered it: %q", got)
				}
				return
			}
			if fake.reads == 0 {
				t.Errorf("the pass did not run for an archive through a nanosecond before the cut: %q", got)
			}
			if runs != 0 {
				t.Errorf("a run started on an archive a nanosecond short of the cut: %q", got)
			}
			want := "squash: gt: the run waits for the next day's check: the history archive is through " +
				tc.through.UTC().Format(time.RFC3339) + ", short of the cut " + cut.UTC().Format(time.RFC3339)
			if !strings.Contains(got, want) {
				t.Errorf("the short archive was not deferred naming its through-date and the cut: %q", got)
			}
		})
	}
}

// TestSquashArchiveBudgetStopAtTheCutStartsTheRun pins the post-pass boundary:
// the pass stopped on its budget, but the watermark it recorded on the way sits
// exactly at the cut, which covers it; a nanosecond short does not, and the run
// waits naming both dates. Reading the cut as "after the cut" defers the first
// row, and reading a nanosecond short as covered starts the run for the second.
func TestSquashArchiveBudgetStopAtTheCutStartsTheRun(t *testing.T) {
	t.Parallel()
	cut := squashTestNow.AddDate(0, 0, -7)
	cases := map[string]struct {
		newest time.Time
		runs   bool
	}{
		"exactly at the cut":   {newest: cut, runs: true},
		"one nanosecond short": {newest: cut.Add(-time.Nanosecond), runs: false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, logs := squashDueDaemon(t)
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			seedSquashArchiveThrough(t, d, cut.Add(-2*time.Hour))
			d.patrolConfig.Patrols.ScheduledMaintenance.ArchiveBudget = "10m"
			// One commit per full batch: the second batch records the case's
			// date, and the budget ends the pass there.
			withSquashArchive(t, d, t.TempDir(), []archiveCommit{
				{Hash: "p1", Committer: "gastown/crew/overseer", Date: cut.Add(-time.Hour), Message: "behind"},
				{Hash: "p2", Committer: "gastown/crew/overseer", Date: tc.newest, Message: "at the boundary"},
			}, 1)
			clock := squashTestNow
			d.maint.now = func() time.Time { return clock }
			batch := 0
			read := d.maint.archiveRead
			d.maint.archiveRead = func(ctx context.Context, dm *Daemon, db string, archived map[string]struct{}) ([]archiveCommit, error) {
				out, err := read(ctx, dm, db, archived)
				// The budget runs out once the batch that records the case's
				// date is read.
				batch++
				if batch >= 2 {
					clock = squashTestNow.Add(11 * time.Minute)
				}
				return out, err
			}
			var runs int
			scriptSquashRun(d, &runs, doltsquash.RunResult{}, nil)

			d.runScheduledMaintenance()

			got := logs.String()
			if !strings.Contains(got, "scheduled_maintenance: archive gt dolt_log: stopped at the cycle's 10m0s archive_budget, still behind") {
				t.Errorf("the commit export did not stop on its budget: %q", got)
			}
			if tc.runs {
				if runs != 1 {
					t.Errorf("the run started %d time(s) on an archive recorded at the cut under a budget stop, want 1: %q", runs, got)
				}
				if !strings.Contains(got, "squash: gt: the history archive is through "+
					cut.UTC().Format(time.RFC3339)+", past the cut") {
					t.Errorf("the check did not say the archive at the cut covered it: %q", got)
				}
				return
			}
			if runs != 0 {
				t.Errorf("a run started on an archive a nanosecond short of the cut after a budget stop: %q", got)
			}
			want := "squash: gt: the run waits for the next day's check: the history archive is through " +
				tc.newest.UTC().Format(time.RFC3339) + ", short of the cut " + cut.UTC().Format(time.RFC3339)
			if !strings.Contains(got, want) {
				t.Errorf("the budget-stopped archive was not deferred naming its through-date and the cut: %q", got)
			}
		})
	}
}

// TestSquashArchiveAtTheCutTakesNoScheduledPassGuard: a through-date at the cut
// returns from squashArchiveToCut before the pass's guard, so the check never
// consults it. The guard is held here, and the check still reaches the run: the
// run's own take of the flag is what defers it. A step that asked the guard
// would name the scheduled archive pass instead, as it does for a zero
// through-date in TestSquashArchiveWaitsForTheScheduledPass.
func TestSquashArchiveAtTheCutTakesNoScheduledPassGuard(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	cut := squashTestNow.AddDate(0, 0, -7)
	seedSquashArchiveThrough(t, d, cut)
	fake := withSquashArchive(t, d, t.TempDir(), nil, 0)
	if !d.maintenanceGCRunning.CompareAndSwap(false, true) {
		t.Fatal("the maintenance gc flag was already held")
	}
	defer d.maintenanceGCRunning.Store(false)

	d.runScheduledMaintenance()

	got := logs.String()
	if fake.reads != 0 {
		t.Errorf("the pass ran beside the held flag for an archive through the cut: %d read(s)", fake.reads)
	}
	if strings.Contains(got, "the scheduled archive pass is running") {
		t.Errorf("the archive step consulted the scheduled-pass guard for an archive through the cut: %q", got)
	}
	if !strings.Contains(got, "squash: gt: the maintenance gc flag is held — the run waits for the next check") {
		t.Errorf("the check did not reach the run for an archive through the cut: %q", got)
	}
}

// TestSquashArchiveFailedExportDefersTheRunNamingTheError: a commit export that
// failed with its through-date behind the cut does not cover it. At the seam the
// result is not Reached and the error carries the export's own error; through
// the check the deferral names that error and no run starts.
func TestSquashArchiveFailedExportDefersTheRunNamingTheError(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	cut := squashTestNow.AddDate(0, 0, -7)
	seedSquashArchiveThrough(t, d, time.Time{})
	exportErr := errors.New("dolt_log read failed")

	out, err := d.squashArchiveAfterPass("gt", cut, map[string]archiveDatabaseOutcome{
		"gt": {commits: archiveExportOutcome{stop: archiveStopFailed, err: exportErr}},
	})
	if err == nil || !errors.Is(err, exportErr) {
		t.Fatalf("a failed commit export returned %v, want the export's error", err)
	}
	if out.Reached {
		t.Error("a failed commit export was read as reaching the cut")
	}

	// The check drives the same stop from the read failing, as production does.
	withSquashArchive(t, d, t.TempDir(), nil, 0)
	d.maint.archiveRead = func(context.Context, *Daemon, string, map[string]struct{}) ([]archiveCommit, error) {
		return nil, exportErr
	}
	ran := false
	d.maint.squashRun = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
		ran = true
		return doltsquash.RunResult{}, nil
	}
	d.runScheduledMaintenance()

	want := "squash: gt: the run waits for the next day's check: the history archive did not reach the cut " +
		cut.UTC().Format(time.RFC3339) +
		": the history archive's commit export failed: reading dolt_log: " + exportErr.Error()
	if got := logs.String(); !strings.Contains(got, want) {
		t.Errorf("the failed export was not deferred naming its error: %q", got)
	}
	if ran {
		t.Error("a run started on an archive whose commit export failed")
	}
}

// TestSquashArchiveNextDayContinuesFromTheWatermark: a short pass records its
// through-date, and the next day's check reads only the commits after it, then
// the run starts. Restarting the pass from the beginning re-reads archived
// commits and fails here.
func TestSquashArchiveNextDayContinuesFromTheWatermark(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	cut := squashTestNow.AddDate(0, 0, -7)
	commits := []archiveCommit{
		{Hash: "n1", Committer: "gastown/crew/overseer", Date: cut.Add(-3 * time.Hour), Message: "older"},
		{Hash: "n2", Committer: "gastown/crew/overseer", Date: cut.Add(-2 * time.Hour), Message: "older still"},
		{Hash: "n3", Committer: "gastown/crew/overseer", Date: cut.Add(-time.Hour), Message: "older too"},
	}
	seedSquashArchiveThrough(t, d, time.Time{})
	withSquashArchive(t, d, t.TempDir(), commits, 2)
	d.maint.archiveMaxBatches = 1
	clock := squashTestNow
	d.maint.now = func() time.Time { return clock }
	read := d.maint.archiveRead
	var reads []archiveCommit
	d.maint.archiveRead = func(ctx context.Context, dm *Daemon, db string, archived map[string]struct{}) ([]archiveCommit, error) {
		out, err := read(ctx, dm, db, archived)
		reads = append(reads, out...)
		return out, err
	}
	d.runScheduledMaintenance()

	watermark, err := d.squashArchiveThrough("gt")
	if err != nil || !watermark.Equal(commits[1].Date) {
		t.Fatalf("the short pass recorded through %s (%v), want %s", watermark, err, commits[1].Date)
	}

	// The first night's backup is over a day old by the next check: write one.
	clock = squashTestNow.AddDate(0, 0, 1)
	writeSquashBackup(t, squashBackupRoot(t, d), clock.Add(-6*time.Hour), clock.Add(-6*time.Hour+7*time.Second), 1<<20)
	reads = nil
	d.runScheduledMaintenance()

	if len(reads) == 0 {
		t.Fatal("the next day's check read no commit")
	}
	for _, c := range reads {
		if !c.Date.After(watermark) {
			t.Errorf("the next day's pass re-read commit %s dated %s, at or before the watermark %s", c.Hash, c.Date, watermark)
		}
	}
	if !strings.Contains(logs.String(), "reading the branches") {
		t.Errorf("the run did not start on the next day's check: %q", logs.String())
	}
}

// TestSquashArchiveAlreadyPastTheCutIsNotArchivedAgain is the bead's second box:
// the archive's record is already past the cut, so the pass is not run at all —
// the commit read is never made — and the run starts.
func TestSquashArchiveAlreadyPastTheCutIsNotArchivedAgain(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	fake := withSquashArchive(t, d, t.TempDir(), nil, 0)

	d.runScheduledMaintenance()

	if fake.reads != 0 {
		t.Errorf("the pass read dolt_log %d time(s) for a database already past the cut", fake.reads)
	}
	got := logs.String()
	want := "squash: gt: the history archive is through " +
		squashTestNow.Add(-time.Hour).UTC().Format(time.RFC3339) + ", past the cut"
	if !strings.Contains(got, want) {
		t.Errorf("the check did not say the archive already covered the cut: %q", got)
	}
	if !strings.Contains(got, "reading the branches") {
		t.Errorf("the run did not start on an archive past the cut: %q", got)
	}
}

// TestSquashArchiveBehindTheCutStillRunsThePass is the first row: an archive
// record that is non-zero but still before the cut is not coverage. The pass
// runs — the commit read is made — and only the pass's result decides the run:
// one that ends short of the cut leaves the run waiting, one that reaches the
// cut starts it.
func TestSquashArchiveBehindTheCutStillRunsThePass(t *testing.T) {
	t.Parallel()
	cut := squashTestNow.AddDate(0, 0, -7)
	through := cut.Add(-2 * time.Hour)
	cases := map[string]struct {
		commits []archiveCommit
		limit   int
		runs    bool
	}{
		"the pass stops short of the cut": {
			commits: []archiveCommit{
				{Hash: "s1", Committer: "gastown/crew/overseer", Date: cut.Add(-90 * time.Minute), Message: "behind"},
				{Hash: "s2", Committer: "gastown/crew/overseer", Date: cut.Add(-time.Hour), Message: "still behind"},
			},
			limit: 1,
			runs:  false,
		},
		"the pass reaches the cut": {
			commits: []archiveCommit{
				{Hash: "r1", Committer: "gastown/crew/overseer", Date: cut.Add(-time.Hour), Message: "behind"},
				{Hash: "r2", Committer: "gastown/crew/overseer", Date: cut.Add(time.Hour), Message: "past the cut"},
			},
			limit: 0,
			runs:  true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, logs := squashDueDaemon(t)
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			seedSquashArchiveThrough(t, d, through)
			fake := withSquashArchive(t, d, t.TempDir(), tc.commits, tc.limit)
			d.maint.archiveMaxBatches = 1
			var runs int
			scriptSquashRun(d, &runs, doltsquash.RunResult{}, nil)

			d.runScheduledMaintenance()

			if fake.reads == 0 {
				t.Errorf("the pass did not run for an archive through %s, behind the cut %s: %q",
					through.UTC().Format(time.RFC3339), cut.UTC().Format(time.RFC3339), logs.String())
			}
			if tc.runs {
				if runs != 1 {
					t.Errorf("the run did not start once the pass reached the cut: %d run(s): %q", runs, logs.String())
				}
				return
			}
			if runs != 0 {
				t.Errorf("a run started on an archive short of the cut: %d run(s): %q", runs, logs.String())
			}
			want := "squash: gt: the run waits for the next day's check: the history archive is through " +
				tc.commits[0].Date.UTC().Format(time.RFC3339) + ", short of the cut " + cut.UTC().Format(time.RFC3339)
			if got := logs.String(); !strings.Contains(got, want) {
				t.Errorf("the short pass was not deferred naming its through-date and the cut: %q", got)
			}
		})
	}
}

// TestSquashArchiveRunReceivesTheCutTheArchiveWasAskedToReach is the second row: the
// run squashes to the archive's cut, dec.Cut, and not one a step moves. The
// seam runSquashDatabase hands doltsquash.Run carries the cut it was given, so a
// cut moved past dec.Cut — which would discard commits the archive was never
// asked to cover — fails here.
func TestSquashArchiveRunReceivesTheCutTheArchiveWasAskedToReach(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	var got time.Time
	runs := 0
	d.maint.squashRun = func(_ context.Context, in doltsquash.RunInput) (doltsquash.RunResult, error) {
		runs++
		got = in.Cut
		return doltsquash.RunResult{}, nil
	}

	d.runScheduledMaintenance()

	want := squashTestNow.Add(-7 * 24 * time.Hour)
	if runs != 1 {
		t.Fatalf("the check started %d runs, want 1: %q", runs, logs.String())
	}
	if !got.Equal(want) {
		t.Errorf("the run received cut %s, want %s (dec.Cut, to the nanosecond)",
			got.UTC().Format(time.RFC3339Nano), want.UTC().Format(time.RFC3339Nano))
	}
}

// TestSquashArchiveRunsWhileTheTownIsHeld is the bead's third box: the archive
// pass takes no dispatch hold. The operator's dispatch hold is in place and the
// gc's quiet-work guard reports the daemon busy, yet neither is asked or waited
// on: the pass writes, the run starts under the hold. (The pass does take the
// maintenance gc flag, which is free here; TestSquashArchiveWaitsForTheScheduledPass
// drives the held case.)
func TestSquashArchiveRunsWhileTheTownIsHeld(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	seedSquashArchiveThrough(t, d, time.Time{})
	commits := []archiveCommit{
		{Hash: "b1", Committer: "gastown/crew/overseer", Date: squashTestNow.Add(-time.Hour), Message: "fresh"},
	}
	withSquashArchive(t, d, t.TempDir(), commits, 0)
	if err := os.WriteFile(dispatch.HoldFilePath(d.config.TownRoot), []byte("held\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	quietCalls := 0
	d.maint.quiet = func(*Daemon) (bool, string) {
		quietCalls++
		return false, "daemon has work in flight"
	}

	d.runScheduledMaintenance()

	if quietCalls != 0 {
		t.Errorf("the archive step asked the gc's hold guard %d time(s): the pass takes no dispatch hold", quietCalls)
	}
	got := logs.String()
	if !strings.Contains(got, "squash: gt: the history archive is through "+
		commits[0].Date.UTC().Format(time.RFC3339)+", past the cut") {
		t.Errorf("the archive did not run under the hold: %q", got)
	}
	if !strings.Contains(got, "reading the branches") {
		t.Errorf("the run did not start under the hold: %q", got)
	}
}

// TestSquashArchiveWaitsForTheScheduledPass is the rework's first box: the
// scheduled archive pass holds the maintenance gc flag while it runs, so the
// squash path must not run a second pass beside it. The check defers the run to
// the next day's check — the pass reads no Dolt, no run starts, no run is
// recorded and the daily gate holds — and the flag stays the scheduled pass's to
// release.
func TestSquashArchiveWaitsForTheScheduledPass(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	seedSquashArchiveThrough(t, d, time.Time{})
	fake := withSquashArchive(t, d, t.TempDir(), []archiveCommit{
		{Hash: "g1", Committer: "gastown/crew/overseer", Date: squashTestNow.Add(-time.Hour), Message: "fresh"},
	}, 0)
	if !d.maintenanceGCRunning.CompareAndSwap(false, true) {
		t.Fatal("the maintenance gc flag was already held")
	}
	defer d.maintenanceGCRunning.Store(false)

	d.runScheduledMaintenance()

	got := logs.String()
	want := "squash: gt: the run waits for the next day's check: the scheduled archive pass is running"
	if !strings.Contains(got, want) {
		t.Errorf("the held flag was not named as the reason the run waits: %q", got)
	}
	if fake.reads != 0 {
		t.Errorf("the squash path ran the archive pass %d time(s) while the scheduled pass held the flag", fake.reads)
	}
	if strings.Contains(got, "reading the branches") {
		t.Errorf("a run started while the scheduled archive pass held the flag: %q", got)
	}
	st, err := loadMaintenanceGCState(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Squash["gt"].LastRun.IsZero() {
		t.Errorf("a deferred run recorded a run: %+v", st.Squash["gt"])
	}
	if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter+time.Minute), squashCheckInterval); due.due {
		t.Error("a deferred run made the check due again before the next day")
	}
}

// TestSquashArchiveFreesTheFlagWhenThePassEnds is the rework's second box: with
// the flag free the squash path's own pass runs, and the flag is free when it
// ends, so the cycle after it is not refused a pass that is no longer running.
func TestSquashArchiveFreesTheFlagWhenThePassEnds(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	seedSquashArchiveThrough(t, d, time.Time{})
	fake := withSquashArchive(t, d, t.TempDir(), []archiveCommit{
		{Hash: "h1", Committer: "gastown/crew/overseer", Date: squashTestNow.Add(-time.Hour), Message: "fresh"},
	}, 0)

	d.runScheduledMaintenance()

	if fake.reads == 0 {
		t.Errorf("the pass did not run with the flag free: %q", logs.String())
	}
	if d.maintenanceGCRunning.Load() {
		t.Error("the squash path left the maintenance gc flag held after the pass ended")
	}
}

// TestSquashRunWaitsForTheGCCycle is the bead's first box: a cycle holds the
// flag the run takes, so no run starts, the check says why and is due again
// after squashCheckRetryAfter, and the cycle's flag is not released by a check
// that never took it.
func TestSquashRunWaitsForTheGCCycle(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	var calls int
	scriptSquashRun(d, &calls, doltsquash.RunResult{}, nil)
	if !d.maintenanceGCRunning.CompareAndSwap(false, true) {
		t.Fatal("the maintenance gc flag was already held")
	}
	defer d.maintenanceGCRunning.Store(false)

	d.runScheduledMaintenance()

	got := logs.String()
	if !strings.Contains(got, "squash: gt: the maintenance gc flag is held — the run waits for the next check") {
		t.Errorf("the held flag was not named as the reason the run waits: %q", got)
	}
	if calls != 0 {
		t.Errorf("the check started %d run(s) while a cycle held the flag", calls)
	}
	st, err := loadMaintenanceGCState(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Squash["gt"].LastRun.IsZero() {
		t.Errorf("a deferred run recorded a run: %+v", st.Squash["gt"])
	}
	if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter+time.Minute), squashCheckInterval); !due.due {
		t.Error("a run deferred by the gc flag did not make the check due again after the retry delay")
	}
	if !d.maintenanceGCRunning.Load() {
		t.Error("the check released a flag it did not take")
	}
}

// TestSquashRunHoldsTheFlagForItsLength is the bead's second box for a free
// flag: the run starts and holds it for its own length, and it is free
// afterwards on every path — a completed run and a failed one alike.
func TestSquashRunHoldsTheFlagForItsLength(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ runErr error }{
		"a completed run": {},
		"a failed run":    {runErr: errors.New("doltsquash: the catch-up: read failed")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, logs := squashDueDaemon(t)
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			calls, heldDuringRun := 0, false
			d.maint.squashRun = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
				calls++
				heldDuringRun = d.maintenanceGCRunning.Load()
				return doltsquash.RunResult{}, tc.runErr
			}

			d.runScheduledMaintenance()

			if calls != 1 {
				t.Fatalf("the check started %d runs, want 1", calls)
			}
			if !heldDuringRun {
				t.Errorf("the run did not hold the maintenance gc flag while it ran: %q", logs.String())
			}
			if d.maintenanceGCRunning.Load() {
				t.Errorf("the check left the maintenance gc flag held after the run ended: %q", logs.String())
			}
		})
	}
}

// TestSquashRunReleasesTheDoltMaintMutex pins that a lost doltMaintMu release would silently stop every Dolt task and gc (gt-f6fo2i).
func TestSquashRunReleasesTheDoltMaintMutex(t *testing.T) {
	t.Parallel()
	failed := errors.New("doltsquash: the catch-up: read failed")
	cases := map[string]struct {
		runErr, wantErr error
		holdReader      bool
		wantCalls       int
	}{
		"a completed run":        {wantCalls: 1},
		"a failed run":           {runErr: failed, wantErr: failed, wantCalls: 1},
		"refused by a Dolt task": {wantErr: errSquashDoltTaskInFlight, holdReader: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := squashDueDaemon(t)
			var calls int
			scriptSquashRun(d, &calls, doltsquash.RunResult{}, tc.runErr)
			release := func() {}
			if tc.holdReader {
				var ok bool
				if release, ok = d.tryDoltTask("doctor_dog"); !ok {
					t.Fatal("the Dolt task could not take the read side")
				}
			}
			_, err := d.runSquashDatabaseExclusive(context.Background(), "gt", squashTestNow, &agentconfig.SquashSettings{MaxRuntime: time.Minute})
			if !errors.Is(err, tc.wantErr) || calls != tc.wantCalls {
				t.Fatalf("returned %v after %d run(s), want %v after %d", err, calls, tc.wantErr, tc.wantCalls)
			}
			if tc.holdReader {
				if d.maintenanceGCRunning.Load() {
					t.Error("the refused call left the gc flag held")
				}
				if d.doltMaintMu.TryLock() {
					d.doltMaintMu.Unlock()
					t.Fatal("the refused call released the Dolt task's hold")
				}
			}
			release()
			assertSquashMaintMuFree(t, d)
		})
	}
}

// assertSquashMaintMuFree fails when doltMaintMu is left held, releasing its probe.
func assertSquashMaintMuFree(t *testing.T, d *Daemon) {
	t.Helper()
	if !d.doltMaintMu.TryLock() {
		t.Fatal("the squash path left doltMaintMu held")
	}
	d.doltMaintMu.Unlock()
}

// TestSquashRunFreesBothGuardsOnEveryEnd: a finished run, a failed run and a run
// the run marker refuses each leave the gc flag and doltMaintMu free, so a
// following take of either succeeds. The marker row holds the real marker with
// another daemon's flock, so doltsquash.Run refuses it before any statement.
func TestSquashRunFreesBothGuardsOnEveryEnd(t *testing.T) {
	t.Parallel()
	failed := errors.New("doltsquash: the catch-up: read failed")
	cases := map[string]struct {
		runErr, wantErr error
		holdMarker      bool
		wantCalls       int
	}{
		"a finished run":           {wantCalls: 1},
		"a failed run":             {runErr: failed, wantErr: failed, wantCalls: 1},
		"a run the marker refuses": {wantErr: doltsquash.ErrRunMarkerHeld, holdMarker: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := squashDueDaemon(t)
			var calls int
			if tc.holdMarker {
				path := squashMarkerPath(d.config.TownRoot)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				release, ok, err := lock.FlockTryAcquire(path)
				if err != nil || !ok {
					t.Fatalf("taking the other daemon's marker: ok=%v err=%v", ok, err)
				}
				defer release()
			} else {
				scriptSquashRun(d, &calls, doltsquash.RunResult{}, tc.runErr)
			}

			_, err := d.runSquashDatabaseExclusive(context.Background(), "gt", squashTestNow, &agentconfig.SquashSettings{MaxRuntime: time.Minute})

			if !errors.Is(err, tc.wantErr) || calls != tc.wantCalls {
				t.Fatalf("returned %v after %d run(s), want %v after %d", err, calls, tc.wantErr, tc.wantCalls)
			}
			if !d.maintenanceGCRunning.CompareAndSwap(false, true) {
				t.Fatal("the squash path left the maintenance gc flag held")
			}
			d.maintenanceGCRunning.Store(false)
			assertSquashMaintMuFree(t, d)
		})
	}
}

// TestSquashRunFreesBothGuardsWhenTheRunPanics is the panic box: a run that
// panics is recovered by the caller after both defers have run, so neither the
// gc flag nor doltMaintMu is left held by the unwinding.
func TestSquashRunFreesBothGuardsWhenTheRunPanics(t *testing.T) {
	t.Parallel()
	d, _, _ := squashDueDaemon(t)
	var calls int
	d.maint.squashRun = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
		calls++
		panic("the engine panicked")
	}

	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("the panicking run was not recovered")
			}
		}()
		_, _ = d.runSquashDatabaseExclusive(context.Background(), "gt", squashTestNow, &agentconfig.SquashSettings{MaxRuntime: time.Minute})
	}()

	if calls != 1 {
		t.Fatalf("the call started %d run(s), want 1", calls)
	}
	if d.maintenanceGCRunning.Load() {
		t.Error("a panicking run left the maintenance gc flag held")
	}
	assertSquashMaintMuFree(t, d)
}

// TestSquashRunHolder pins the holder name the squash run leaves on the gc flag
// (gt-w4xl61): it names its database while it holds the flag, and the name is
// empty once the run returns, panics included, and after a take refused by a
// Dolt task.
func TestSquashRunHolder(t *testing.T) {
	t.Parallel()
	const want = "squash run of gt"
	failed := errors.New("doltsquash: the catch-up: read failed")
	cases := map[string]struct {
		runErr     error
		panics     bool
		holdReader bool
		wantErr    error
		wantCalls  int
	}{
		"a completed run":        {wantCalls: 1},
		"a failed run":           {runErr: failed, wantErr: failed, wantCalls: 1},
		"a run that panics":      {panics: true, wantCalls: 1},
		"refused by a Dolt task": {holdReader: true, wantErr: errSquashDoltTaskInFlight},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := squashDueDaemon(t)
			var calls int
			var during string
			d.maint.squashRun = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
				calls++
				during, _ = d.maintenanceFlagHolder.Load().(string)
				if tc.panics {
					panic("the engine panicked")
				}
				return doltsquash.RunResult{}, tc.runErr
			}
			if tc.holdReader {
				release, ok := d.tryDoltTask("doctor_dog")
				if !ok {
					t.Fatal("the Dolt task could not take the read side")
				}
				defer release()
			}

			var err error
			panicked := false
			func() {
				defer func() { panicked = recover() != nil }()
				_, err = d.runSquashDatabaseExclusive(context.Background(), "gt", squashTestNow, &agentconfig.SquashSettings{MaxRuntime: time.Minute})
			}()
			if panicked != tc.panics || !errors.Is(err, tc.wantErr) || calls != tc.wantCalls {
				t.Fatalf("panicked=%v, returned %v after %d run(s); want panicked=%v, %v after %d", panicked, err, calls, tc.panics, tc.wantErr, tc.wantCalls)
			}
			if tc.wantCalls == 1 && during != want {
				t.Errorf("the run named the flag's holder %q, want %q", during, want)
			}
			if after, _ := d.maintenanceFlagHolder.Load().(string); after != "" {
				t.Errorf("the holder %q outlived the run", after)
			}
		})
	}
}

// TestSquashRunLeavesAnotherHoldersName pins that the squash run's clear never
// erases a name another holder set (gt-w4xl61): a run that ends, and a run the
// gc flag refuses, each leave the other holder's name in place.
func TestSquashRunLeavesAnotherHoldersName(t *testing.T) {
	t.Parallel()
	const other = "maintenance gc cycle"
	cases := map[string]struct {
		flagHeld  bool
		wantErr   error
		wantCalls int
	}{
		"a run that ends":           {wantCalls: 1},
		"a run the gc flag refuses": {flagHeld: true, wantErr: errSquashGCRunning},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := squashDueDaemon(t)
			var calls int
			d.maint.squashRun = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
				calls++
				d.maintenanceFlagHolder.Store(other)
				return doltsquash.RunResult{}, nil
			}
			if tc.flagHeld {
				d.maintenanceGCRunning.Store(true)
				d.maintenanceFlagHolder.Store(other)
			}

			_, err := d.runSquashDatabaseExclusive(context.Background(), "gt", squashTestNow, &agentconfig.SquashSettings{MaxRuntime: time.Minute})
			if !errors.Is(err, tc.wantErr) || calls != tc.wantCalls {
				t.Fatalf("returned %v after %d run(s), want %v after %d", err, calls, tc.wantErr, tc.wantCalls)
			}
			if after, _ := d.maintenanceFlagHolder.Load().(string); after != other {
				t.Errorf("the holder is %q, want the other holder's %q kept", after, other)
			}
		})
	}
}

// TestMaintenanceGCFlagHolderNamesTheCycle pins that the gc cycle names itself
// in the maintenance flag's holder (gt-iukjfo): a tick it refuses names the
// cycle, a hold no one named reads as another maintenance task, and the name is
// gone once the cycle returns.
func TestMaintenanceGCFlagHolderNamesTheCycle(t *testing.T) {
	t.Parallel()
	// startHeldCycle starts a cycle and captures its dispatched body instead of
	// running it, so the flag stays held while the test looks at it.
	startHeldCycle := func(t *testing.T) (*Daemon, *bytes.Buffer, func()) {
		t.Helper()
		d, logs := gcTestDaemon(t)
		withGCFakes(t, d)
		var cycle func()
		d.maint.dispatch = func(fn func()) { cycle = fn }
		d.startMaintenanceGC([]string{"hq"}, gcTestNow.Add(time.Hour), nil, true)
		if cycle == nil {
			t.Fatal("startMaintenanceGC dispatched no cycle")
		}
		return d, logs, cycle
	}

	t.Run("a gc cycle's hold names the cycle", func(t *testing.T) {
		t.Parallel()
		d, logs, _ := startHeldCycle(t)

		logs.Reset()
		d.startMaintenanceGC([]string{"hq"}, gcTestNow.Add(time.Hour), nil, true)

		want := "scheduled_maintenance: the maintenance flag is held by gc cycle — skipping this tick"
		if got := strings.TrimSpace(logs.String()); got != want {
			t.Errorf("refused tick logged %q, want %q", got, want)
		}
	})

	t.Run("an unnamed hold reads as another maintenance task", func(t *testing.T) {
		t.Parallel()
		d, logs := gcTestDaemon(t)
		// A take that stores no name, such as the catch-up backup.
		d.maintenanceGCRunning.Store(true)

		d.startMaintenanceGC([]string{"hq"}, gcTestNow.Add(time.Hour), nil, true)

		want := "scheduled_maintenance: the maintenance flag is held by another maintenance task — skipping this tick"
		if got := strings.TrimSpace(logs.String()); got != want {
			t.Errorf("refused tick logged %q, want %q", got, want)
		}
	})

	t.Run("the holder clears when the cycle ends", func(t *testing.T) {
		t.Parallel()
		d, _, cycle := startHeldCycle(t)

		cycle()

		if holder, _ := d.maintenanceFlagHolder.Load().(string); holder != "" {
			t.Errorf("the holder %q outlived the cycle", holder)
		}
		if d.maintenanceGCRunning.Load() {
			t.Error("the flag is still held after the cycle ended")
		}
	})
}

// TestSquashRunRefusedByTheGCCycleLeavesTheMutexFree is the flag box: a call
// refused by a held gc flag returns before doltMaintMu is taken, so the flag's
// holder takes the mutex itself, and the flag stays the holder's until it
// releases it. The test holds doltMaintMu's write side before the call: a call
// that takes the mutex before it checks the flag finds it held and returns
// errSquashDoltTaskInFlight, even when it would release the mutex at once, so
// the error check fails for it (gt-ejurd4).
func TestSquashRunRefusedByTheGCCycleLeavesTheMutexFree(t *testing.T) {
	t.Parallel()
	d, _, _ := squashDueDaemon(t)
	var calls int
	scriptSquashRun(d, &calls, doltsquash.RunResult{}, nil)
	if !d.maintenanceGCRunning.CompareAndSwap(false, true) {
		t.Fatal("the maintenance gc flag was already held")
	}
	defer d.maintenanceGCRunning.Store(false)
	d.doltMaintMu.Lock() // the test's own hold: the refused call must not need the mutex

	_, err := d.runSquashDatabaseExclusive(context.Background(), "gt", squashTestNow, &agentconfig.SquashSettings{MaxRuntime: time.Minute})
	d.doltMaintMu.Unlock()
	if !errors.Is(err, errSquashGCRunning) {
		t.Fatalf("returned %v, want %v", err, errSquashGCRunning)
	}
	if calls != 0 {
		t.Errorf("the refused call started %d run(s)", calls)
	}

	assertSquashMaintMuFree(t, d)
	if !d.maintenanceGCRunning.Load() {
		t.Fatal("the refused call released the gc flag it did not take")
	}
}

// TestSquashRunInFlightRefusesAGCCycle is the bead's second box for the other
// direction: a gc cycle started while a squash run is in flight is refused by
// its own CompareAndSwap, so nothing is dispatched beside the run and the run
// releases the flag when it ends.
func TestSquashRunInFlightRefusesAGCCycle(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	started, release := make(chan struct{}), make(chan struct{})
	// The stub waits on release inside the check's goroutine: closing it on cleanup
	// frees that goroutine when an assertion below fails before the test releases it.
	var releaseOnce sync.Once
	releaseRun := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseRun)
	d.maint.squashRun = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
		close(started)
		<-release
		return doltsquash.RunResult{}, nil
	}
	dispatched := 0
	d.maint.dispatch = func(func()) { dispatched++ }
	step, err := d.squashStep()
	if err != nil || step == nil {
		t.Fatalf("the squash step did not build: step=%v err=%v", step, err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.runSquashCheck(step, squashTestNow)
	}()
	waitClosed(t, started, "the squash run to start")
	if !d.maintenanceGCRunning.Load() {
		t.Fatal("the run did not hold the maintenance gc flag")
	}

	d.startMaintenanceGC([]string{"gt"}, time.Time{}, nil, true)

	if dispatched != 0 {
		t.Errorf("a gc cycle was dispatched %d time(s) while a squash run was in flight", dispatched)
	}
	if !strings.Contains(logs.String(), "scheduled_maintenance: the maintenance flag is held by squash run of gt — skipping this tick") {
		t.Errorf("the gc cycle did not name the squash run as the reason it was refused: %q", logs.String())
	}

	releaseRun()
	waitClosed(t, done, "the squash check to end after the run was released")
	if d.maintenanceGCRunning.Load() {
		t.Error("the squash run left the maintenance gc flag held after it ended")
	}
}

// TestSquashRunWaitsForADoltTask: a Dolt task holds doltMaintMu's read side, so
// no run starts, the gc flag is released and the check retries; without the take
// the run starts and the run count fails.
func TestSquashRunWaitsForADoltTask(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	var calls int
	scriptSquashRun(d, &calls, doltsquash.RunResult{}, nil)
	d.doltMaintMu.RLock() // a daemon Dolt task in flight
	defer d.doltMaintMu.RUnlock()

	d.runScheduledMaintenance()

	if !strings.Contains(logs.String(), "squash: gt: a daemon Dolt task or the gc holds the Dolt maintenance mutex — the run waits for the next check") {
		t.Errorf("the held mutex was not named as the reason the run waits: %q", logs.String())
	}
	if calls != 0 {
		t.Errorf("the check started %d run(s) while a Dolt task held the mutex", calls)
	}
	if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter+time.Minute), squashCheckInterval); !due.due {
		t.Error("a run deferred by a Dolt task was not due again after the retry delay")
	}
	if d.maintenanceGCRunning.Load() {
		t.Error("the check left the maintenance gc flag it took held")
	}
}

// TestSquashArchiveThroughDateIsTheArchivesRecord is the bead's fourth box: the
// through-date is read from the archive's own record, not taken from the cut or
// the clock. The pass writes three commits, and the check's line and the state
// both name the newest commit it wrote.
func TestSquashArchiveThroughDateIsTheArchivesRecord(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	seedSquashArchiveThrough(t, d, time.Time{})
	dir := t.TempDir()
	commits := []archiveCommit{
		{Hash: "d1", Committer: "gastown/crew/overseer", Date: squashTestNow.Add(-2 * time.Hour), Message: "one"},
		{Hash: "d2", Committer: "gastown/crew/overseer", Date: squashTestNow.Add(-90 * time.Minute), Message: "two"},
		{Hash: "d3", Committer: "gastown/crew/overseer", Date: squashTestNow.Add(-time.Hour), Message: "three"},
	}
	withSquashArchive(t, d, dir, commits, 0)

	d.runScheduledMaintenance()

	st, err := loadMaintenanceGCState(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	if wm := st.ArchiveWatermarks["gt"]; !wm.Date.Equal(commits[2].Date) || !slices.Equal(wm.Hashes, []string{"d3"}) {
		t.Errorf("the archive's record is %+v, want the newest commit written %v with its hash", wm, commits[2].Date)
	}
	got := logs.String()
	if !strings.Contains(got, "squash: gt: the history archive is through "+
		commits[2].Date.UTC().Format(time.RFC3339)+", past the cut") {
		t.Errorf("the check did not read the archive's through-date: %q", got)
	}
	if !strings.Contains(got, "reading the branches") {
		t.Errorf("the run did not start once the archive covered the cut: %q", got)
	}
	rows := readArchiveCSV(t, filepath.Join(dir, archiveFileName("dolt-log", "gt", squashTestNow)))
	if len(rows) != len(commits)+1 {
		t.Errorf("the archive holds %d row(s) and a header, want the pass's %d rows", len(rows)-1, len(commits))
	}
}

// TestSquashArchiveRanDryShortOfTheCutStillRuns: a database whose newest commit
// is older than the cut can never move its through-date to it. A short batch
// means the whole log is written out, so every commit the cut discards is
// archived and the run goes ahead rather than waiting forever for a date the
// archive cannot reach.
func TestSquashArchiveRanDryShortOfTheCutStillRuns(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	cut := squashTestNow.AddDate(0, 0, -7)
	commits := []archiveCommit{
		{Hash: "e1", Committer: "gastown/crew/overseer", Date: cut.Add(-48 * time.Hour), Message: "quiet"},
		{Hash: "e2", Committer: "gastown/crew/overseer", Date: cut.Add(-24 * time.Hour), Message: "quieter"},
	}
	seedSquashArchiveThrough(t, d, time.Time{})
	// Two commits are short of the default batch bound: the pass runs dry.
	withSquashArchive(t, d, t.TempDir(), commits, 0)

	d.runScheduledMaintenance()

	got := logs.String()
	want := "squash: gt: the history archive is through " + commits[1].Date.UTC().Format(time.RFC3339) +
		", short of the cut " + cut.UTC().Format(time.RFC3339) + ", and its log has nothing more to write"
	if !strings.Contains(got, want) {
		t.Errorf("a pass that ran dry short of the cut was not read as covering it: %q", got)
	}
	if !strings.Contains(got, "reading the branches") {
		t.Errorf("the run did not start on an archive that wrote its whole log: %q", got)
	}
}

// TestSquashArchivePassWithNoOutcomeIsRefused guards the boundary after the
// pass: maintenanceArchive reports an outcome for every database it is given, so
// a report that lost the database is refused here, never read as "ran dry". The
// zero archiveExportOutcome's stop is archiveStopShort, so the absent outcome
// read as one would start a run on an archive nobody reported on.
func TestSquashArchivePassWithNoOutcomeIsRefused(t *testing.T) {
	t.Parallel()
	d, _, _ := squashDueDaemon(t)

	out, err := d.squashArchiveAfterPass("gt", squashTestNow.AddDate(0, 0, -7), map[string]archiveDatabaseOutcome{})

	if err == nil || !strings.Contains(err.Error(), "reported no outcome for gt") {
		t.Errorf("a pass with no outcome for gt returned %v, want the refusal naming it", err)
	}
	if out.Reached {
		t.Error("a pass with no outcome for gt was read as covering the cut")
	}
}

// TestSquashArchiveRefusesAFailedExportEvenWhenTheStopReadsShort: the error is
// read before the stop. archiveStopShort is the zero stop, so an outcome that
// carries a failed export and no stop of its own would otherwise be read as
// "the whole log was written out" and start the run on an archive nobody
// reported a working pass for.
func TestSquashArchiveRefusesAFailedExportEvenWhenTheStopReadsShort(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		stop archiveStop
	}{
		{"a failed export whose zero stop reads short", archiveStopShort},
		{"a failed export's own stop", archiveStopFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := squashDueDaemon(t)
			seedSquashArchiveThrough(t, d, time.Time{})
			out, err := d.squashArchiveAfterPass("gt", squashTestNow.AddDate(0, 0, -7), map[string]archiveDatabaseOutcome{
				"gt": {commits: archiveExportOutcome{stop: tc.stop, err: errors.New("dolt_log read failed")}},
			})
			if err == nil || !strings.Contains(err.Error(), "commit export failed") {
				t.Errorf("an outcome with a failed export returned %v, want the export's failure", err)
			}
			if out.Reached {
				t.Error("an outcome with a failed export was read as covering the cut")
			}
		})
	}
}

// TestSquashArchiveOffDefersTheRun: a town whose history archive is off cannot
// prove the archive covers the cut, so the run is refused and the check names
// why. An unarchived database must never be squashed.
func TestSquashArchiveOffDefersTheRun(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	seedSquashArchiveThrough(t, d, time.Time{})

	d.runScheduledMaintenance()

	got := logs.String()
	want := "squash: gt: the run waits for the next day's check: the history archive did not reach the cut " +
		squashTestNow.AddDate(0, 0, -7).UTC().Format(time.RFC3339) +
		": the history archive's commit export failed: patrols.scheduled_maintenance.archive_dir is unset in the daemon config — history archiving is off"
	if !strings.Contains(got, want) {
		t.Errorf("a run on a town that does not archive was not deferred naming why: %q", got)
	}
	if strings.Contains(got, "reading the branches") {
		t.Errorf("a run started with history archiving off: %q", got)
	}
}

// TestSquashArchiveRefusesAThroughDateItCannotBound: a through-date with no
// hashes at it cannot say which commits were written, so it is refused rather
// than read as coverage — even when the date itself is past the cut.
func TestSquashArchiveRefusesAThroughDateItCannotBound(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	through := squashTestNow.Add(-time.Hour)
	if err := recordArchiveWatermark(d.config.TownRoot, "gt", ArchiveWatermark{Date: through}, squashTestNow); err != nil {
		t.Fatal(err)
	}
	withSquashArchive(t, d, t.TempDir(), nil, 0)

	d.runScheduledMaintenance()

	got := logs.String()
	if !strings.Contains(got, "the run waits for the next day's check") || !strings.Contains(got, "lists no hashes") {
		t.Errorf("an unboundable through-date was not refused: %q", got)
	}
	if strings.Contains(got, "reading the branches") {
		t.Errorf("a run started on a through-date it could not bound: %q", got)
	}
}

// corruptMaintenanceState replaces the maintenance state file with bytes no
// reader can parse.
func corruptMaintenanceState(t *testing.T, d *Daemon) {
	t.Helper()
	path := maintenanceGCStatePath(d.config.TownRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSquashArchiveRefusesAStateFileItCannotRead: the check reads the state
// file before its readings and the archive step reads it again. A file that
// turns unreadable between the two stops the run, because no through-date can
// be read from it — not read as an archive that is behind or ahead.
func TestSquashArchiveRefusesAStateFileItCannotRead(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	withSquashArchive(t, d, t.TempDir(), nil, 0)
	// The readings open the connection after the check's own state read and
	// before the archive step: break the file there.
	open := d.maint.squashOpenDB
	d.maint.squashOpenDB = func(dsn string) (*sql.DB, error) {
		corruptMaintenanceState(t, d)
		return open(dsn)
	}

	d.runScheduledMaintenance()

	got := logs.String()
	want := "squash: gt: the run waits for the next day's check: the history archive did not reach the cut " +
		squashTestNow.AddDate(0, 0, -7).UTC().Format(time.RFC3339) +
		": reading the history archive's through-date for gt: parse " + maintenanceGCStateFileName
	if !strings.Contains(got, want) {
		t.Errorf("an unreadable through-date was not refused: %q", got)
	}
	if strings.Contains(got, "reading the branches") {
		t.Errorf("a run started on an archive record it could not read: %q", got)
	}
}

// TestSquashArchiveRefusesAStateFileThatBreaksDuringThePass: the pass writes its
// watermark, then the record breaks before the check re-reads it. The coverage is
// unknown, so the run waits rather than reading the record the pass started
// from. The events read runs after the commit export in the same pass, which is
// where the file breaks here.
func TestSquashArchiveRefusesAStateFileThatBreaksDuringThePass(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	seedSquashArchiveThrough(t, d, time.Time{})
	commits := []archiveCommit{
		{Hash: "f1", Committer: "gastown/crew/overseer", Date: squashTestNow.Add(-time.Hour), Message: "fresh"},
	}
	withSquashArchive(t, d, t.TempDir(), commits, 0)
	d.maint.archiveEventsRead = func(context.Context, *Daemon, string, string) (archiveEvents, error) {
		corruptMaintenanceState(t, d)
		return archiveEvents{}, nil
	}

	d.runScheduledMaintenance()

	got := logs.String()
	want := "squash: gt: the run waits for the next day's check: the history archive did not reach the cut " +
		squashTestNow.AddDate(0, 0, -7).UTC().Format(time.RFC3339) +
		": reading the history archive's through-date for gt: parse " + maintenanceGCStateFileName
	if !strings.Contains(got, want) {
		t.Errorf("a record that broke during the pass was not refused: %q", got)
	}
	if strings.Contains(got, "reading the branches") {
		t.Errorf("a run started on a through-date it could not re-read: %q", got)
	}
}

// TestSquashCheckUnreadableReadingsDoNotTrip drives every way a reading can
// fail: each one leaves its input unreadable, logs a WARNING naming it, and
// logs no verdict, because a number nobody could read is not a quiet day's zero.
func TestSquashCheckUnreadableReadingsDoNotTrip(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		// noBackup leaves the backup root empty; every other case has a
		// complete, quiet backup of gt to fail a reading after.
		noBackup bool
		setup    func(t *testing.T, d *Daemon, s *squashFakeServer)
		wantLog  []string
	}{
		{
			name:     "no backup holds the database",
			noBackup: true,
			setup:    func(*testing.T, *Daemon, *squashFakeServer) {},
			wantLog:  []string{"unreadable: backup bytes, backup duration", "backup unreadable: squash: no complete backup holds gt"},
		},
		{
			name:     "the backup root cannot be read",
			noBackup: true,
			setup: func(_ *testing.T, d *Daemon, _ *squashFakeServer) {
				d.maint.backupRoot = func() (string, error) { return "", errors.New("no home") }
			},
			wantLog: []string{"unreadable: backup bytes, backup duration", "the backup root: no home"},
		},
		{
			name:     "the backup root is not a directory",
			noBackup: true,
			setup: func(t *testing.T, d *Daemon, _ *squashFakeServer) {
				notADir := filepath.Join(t.TempDir(), "backups")
				if err := os.WriteFile(notADir, []byte("not a directory"), 0o644); err != nil {
					t.Fatal(err)
				}
				d.maint.backupRoot = func() (string, error) { return notADir, nil }
			},
			wantLog: []string{"unreadable: backup bytes, backup duration", "reading the backups under"},
		},
		{
			name: "the backup's size cannot be measured",
			setup: func(t *testing.T, d *Daemon, _ *squashFakeServer) {
				root := squashBackupRoot(t, d)
				if err := os.RemoveAll(filepath.Join(doltbackup.Dir(root, squashTestNow.Add(-6*time.Hour)), "gt")); err != nil {
					t.Fatal(err)
				}
			},
			wantLog: []string{"unreadable: backup bytes", "measuring the backup of gt"},
		},
		{
			name: "the backup records no finish",
			setup: func(t *testing.T, d *Daemon, _ *squashFakeServer) {
				root := squashBackupRoot(t, d)
				dir := doltbackup.Dir(root, squashTestNow.Add(-6*time.Hour))
				data, err := json.Marshal(doltbackup.Manifest{Started: squashTestNow.Add(-6 * time.Hour), Databases: []string{"gt"}})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, doltbackup.ManifestName), data, 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantLog: []string{"unreadable: backup duration", "cannot be read"},
		},
		{
			name: "the reads fail",
			setup: func(_ *testing.T, _ *Daemon, s *squashFakeServer) {
				s.queryErr = errors.New("connection refused")
			},
			wantLog: []string{"unreadable: query p95", "query p95 unreadable: squash: latency read 1 of 20: connection refused", "main commits unreadable"},
		},
		{
			name: "the connection cannot be opened",
			setup: func(_ *testing.T, d *Daemon, _ *squashFakeServer) {
				d.maint.squashOpenDB = func(string) (*sql.DB, error) {
					return nil, errors.New("bad dsn")
				}
			},
			wantLog: []string{"unreadable: query p95", "opening the connection to gt: bad dsn"},
		},
		{
			name: "the commit count is not a number",
			setup: func(_ *testing.T, _ *Daemon, s *squashFakeServer) {
				s.count = "many"
			},
			wantLog: []string{`the commit count of main read "many", want a number`},
		},
		{
			name: "the commit count is not one record",
			setup: func(_ *testing.T, _ *Daemon, s *squashFakeServer) {
				s.countRecords = 2
			},
			wantLog: []string{"returned 2 records holding 1 values in the first, want one value"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, server, escalations, logs := squashTickDaemon(t, squashEnabled())
			if !tc.noBackup {
				writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<10)
			}
			tc.setup(t, d, server)

			d.runScheduledMaintenance()

			got := logs.String()
			if strings.Contains(got, "no threshold tripped") || strings.Contains(got, "squash: gt: due") {
				t.Errorf("an unreadable reading logged a verdict: %q", got)
			}
			if !strings.Contains(got, "squash: WARNING: gt: the check did not decide, unreadable: ") {
				t.Errorf("an unreadable reading logged no WARNING naming it: %q", got)
			}
			for _, want := range tc.wantLog {
				if !strings.Contains(got, want) {
					t.Errorf("the log does not hold %q: %q", want, got)
				}
			}
			if len(*escalations) != 0 {
				t.Errorf("an unreadable reading escalated: %v", *escalations)
			}
			// A check that could not decide is not a completed day: it is due
			// again after the retry delay, not after the daily gate.
			if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter-time.Minute), squashCheckInterval); due.due {
				t.Error("an undecided check was due again before the retry delay")
			}
			if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter+time.Minute), squashCheckInterval); !due.due {
				t.Error("an undecided check was not due again after the retry delay: the unreadable day set the daily gate")
			}
		})
	}
}

// TestSquashDoltExecReportsAFailedRead drives the two read failures a result
// set can report through Exec, the call site the check reads through: a value
// it cannot scan, and a driver error after the last row.
func TestSquashDoltExecReportsAFailedRead(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*squashFakeServer){
		// driver.Value is any at compile time, so the fake can hand back a
		// value the text scanner refuses.
		"a value that cannot be scanned": func(s *squashFakeServer) { s.rowValue = struct{}{} },
		"a driver error after the last row": func(s *squashFakeServer) {
			s.nextErr = errors.New("read failed")
		},
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := &squashFakeServer{count: "1"}
			set(server)
			db := sql.OpenDB(squashFakeConnector{server: server})
			defer db.Close()

			if _, err := (squashDoltExec{conn: db}).Exec(context.Background(), "SELECT 1"); err == nil {
				t.Error("Exec returned no error for a failed read")
			}
		})
	}
}

// TestSquashRowsRefusesAClosedResultSet drives the column read's failure, which
// a result set Exec opened itself cannot report: it is only closed before the
// read when the read gets one that is already closed.
func TestSquashRowsRefusesAClosedResultSet(t *testing.T) {
	t.Parallel()
	db := sql.OpenDB(squashFakeConnector{server: &squashFakeServer{count: "1"}})
	defer db.Close()
	rows, err := db.QueryContext(context.Background(), "SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := squashRows(rows); err == nil {
		t.Error("squashRows read a closed result set")
	}
}

// squashItemDaemon is a daemon the next tick finds due, with the backup its
// trigger needs written and an escalate seam that records the items a run
// raises.
func squashItemDaemon(t *testing.T) (*Daemon, *squashFakeServer, *[]string) {
	t.Helper()
	d, server, _ := squashDueDaemon(t)
	escalations := captureSquashEscalations(d)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	return d, server, escalations
}

// captureSquashEscalations replaces the escalate seam with a recorder and
// returns it, so a test can assert which items a run raised.
func captureSquashEscalations(d *Daemon) *[]string {
	var items []string
	d.maint.escalate = func(_ *Daemon, source, message string) {
		items = append(items, source+"|"+message)
	}
	return &items
}

// scriptSquashRun replaces the engine for one due database's run, so a
// completed, failed or conflicted run's record is reachable without a server.
// calls counts the runs the check started.
func scriptSquashRun(d *Daemon, calls *int, res doltsquash.RunResult, err error) {
	d.maint.squashRun = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
		*calls++
		return res, err
	}
}

// readSquashLedger is the ledger's lines, empty when no run has been recorded.
func readSquashLedger(t *testing.T, townRoot string) []squashLedgerEntry {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(townRoot, "daemon", squashLedgerFile))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("reading the ledger: %v", err)
	}
	var entries []squashLedgerEntry
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var e squashLedgerEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("the ledger line %q does not parse: %v", line, err)
		}
		entries = append(entries, e)
	}
	return entries
}

// TestSquashRecordDestructiveStatementIsNotARead pins the classification the
// refused-run tests lean on: a reading passes, and the statements a squash
// issues — the UPDATE that marks rows and the CALL that swaps branches — do not.
func TestSquashRecordDestructiveStatementIsNotARead(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		queries []string
		want    bool
	}{
		"no statements":                   {nil, false},
		"readings":                        {[]string{"SELECT COUNT(*) FROM dolt_log('main')", "SHOW FULL TABLES"}, false},
		"an update":                       {[]string{"SELECT COUNT(*) FROM dolt_rebase", "UPDATE dolt_rebase SET action = 'squash'"}, true},
		"a call":                          {[]string{"CALL DOLT_CHECKOUT('main')"}, true},
		"a read and a call in one string": {[]string{"SELECT name FROM dolt_branches; CALL DOLT_CHECKOUT('main')"}, true},

		// Dolt exposes its write procedures as SELECT-callable functions too.
		"a SELECT-callable gc":            {[]string{"SELECT dolt_gc()"}, true},
		"a SELECT-callable reset":         {[]string{"SELECT DOLT_RESET('--hard')"}, true},
		"a SELECT-callable branch delete": {[]string{"SELECT DOLT_BRANCH('-D','x')"}, true},
		// A second statement must not ride in on the word the string opens with.
		"a multi-statement string": {[]string{"SELECT 1; DROP TABLE t"}, true},
		// The opening word needs a boundary after it.
		"a SELECT prefix without a boundary": {[]string{"SELECTED"}, true},
		"a SHOW prefix without a boundary":   {[]string{"SHOWCASE"}, true},

		// The squash's own reads stay reads.
		"a read hash":            {[]string{"SELECT dolt_hashof('main')"}, false},
		"a read table hash":      {[]string{"SELECT dolt_hashof_table('t')"}, false},
		"a read log count":       {[]string{"SELECT COUNT(*) FROM dolt_log('main')"}, false},
		"a read of the branches": {[]string{"SELECT name, hash FROM dolt_branches ORDER BY name"}, false},
		"a trailing semicolon":   {[]string{"SELECT 1;"}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := squashDestructiveSent(tc.queries); got != tc.want {
				t.Errorf("squashDestructiveSent(%q) = %v, want %v", tc.queries, got, tc.want)
			}
		})
	}
}

// TestSquashRecordCompletedRunWritesStateAndLedger is the bead's first box for
// a completed run: its state record names the start and outcome, and its one
// ledger line carries the commits, the three step durations and the retries.
func TestSquashRecordCompletedRunWritesStateAndLedger(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	calls := 0
	scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{
		CommitsBefore: 900,
		CommitsAfter:  40,
		AfterRead:     true,
		Rebase:        2 * time.Second,
		Catchup:       3 * time.Second,
		Swap:          time.Second,
		Tail:          7,
		Retries:       2,
	}}, nil)

	d.runScheduledMaintenance()

	if calls != 1 {
		t.Fatalf("the check started %d runs, want 1", calls)
	}
	st, err := loadMaintenanceGCState(d.config.TownRoot)
	if err != nil {
		t.Fatalf("the run's state record does not read: %v", err)
	}
	rec, ok := st.Squash["gt"]
	if !ok {
		t.Fatalf("the state file holds no record for gt: %+v", st.Squash)
	}
	if !rec.LastRun.Equal(squashTestNow) {
		t.Errorf("the state record holds last run %v, want %v", rec.LastRun, squashTestNow)
	}
	if rec.Outcome != squashOutcomeCompleted {
		t.Errorf("the state record holds outcome %q, want %q", rec.Outcome, squashOutcomeCompleted)
	}
	entries := readSquashLedger(t, d.config.TownRoot)
	if len(entries) != 1 {
		t.Fatalf("the ledger holds %d lines, want 1: %+v", len(entries), entries)
	}
	e := entries[0]
	if e.DB != "gt" || e.Outcome != squashOutcomeCompleted {
		t.Errorf("the ledger line names %q with outcome %q, want gt completed", e.DB, e.Outcome)
	}
	if !e.Started.Equal(squashTestNow) || !e.Finished.Equal(squashTestNow) {
		t.Errorf("the ledger line runs %v to %v, want both %v", e.Started, e.Finished, squashTestNow)
	}
	if e.CommitsBefore != 900 {
		t.Errorf("the ledger line holds %d commits before, want 900", e.CommitsBefore)
	}
	if e.CommitsAfter == nil || *e.CommitsAfter != 40 {
		t.Errorf("the ledger line holds commits after %v, want 40", e.CommitsAfter)
	}
	if e.RebaseMs != 2000 || e.CatchupMs != 3000 || e.SwapMs != 1000 {
		t.Errorf("the ledger line holds step durations %d/%d/%d ms, want 2000/3000/1000", e.RebaseMs, e.CatchupMs, e.SwapMs)
	}
	if e.Tail != 7 || e.Retries != 2 {
		t.Errorf("the ledger line holds tail %d and %d retries, want 7 and 2", e.Tail, e.Retries)
	}
	if e.Error != "" || e.Conflict != "" {
		t.Errorf("a completed run's line carries %q / %q", e.Error, e.Conflict)
	}
	if !strings.Contains(logs.String(), "squash: gt: the run finished") {
		t.Errorf("the check did not log the run as finished: %q", logs.String())
	}
}

// TestSquashRecordFailedRunWritesFailedStateAndLine is the bead's first box for
// a failed run: both records say the run failed and carry why, and the after
// count is absent because the run stopped before the swap.
func TestSquashRecordFailedRunWritesFailedStateAndLine(t *testing.T) {
	t.Parallel()
	d, _, _ := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	calls := 0
	cause := errors.New("doltsquash: the catch-up: read failed")
	scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900}}, cause)

	d.runScheduledMaintenance()

	st, err := loadMaintenanceGCState(d.config.TownRoot)
	if err != nil {
		t.Fatalf("the run's state record does not read: %v", err)
	}
	if rec := st.Squash["gt"]; rec.Outcome != squashOutcomeFailed {
		t.Errorf("the state record holds outcome %q, want %q", rec.Outcome, squashOutcomeFailed)
	}
	entries := readSquashLedger(t, d.config.TownRoot)
	if len(entries) != 1 {
		t.Fatalf("the ledger holds %d lines, want 1: %+v", len(entries), entries)
	}
	if entries[0].Outcome != squashOutcomeFailed || entries[0].Error != cause.Error() {
		t.Errorf("the ledger line holds outcome %q and error %q, want %q and %q",
			entries[0].Outcome, entries[0].Error, squashOutcomeFailed, cause)
	}
	if entries[0].CommitsAfter != nil {
		t.Errorf("a run that stopped before the swap recorded an after count: %d", *entries[0].CommitsAfter)
	}
}

// TestSquashRecordRedactsTheRunError is the bead's boxes for the ledger's
// message: the error strings a Dolt or driver error produces (a MySQL DSN, a
// NAME=value word, a URL with a user and password) are redacted word by word, a
// plain message keeps its words, and a 400-character message is cut to
// ledgerErrorLimit runes ending in "...".
func TestSquashRecordRedactsTheRunError(t *testing.T) {
	t.Parallel()
	const dsn = "user:hunter2@tcp(127.0.0.1:3307)/db"
	long := strings.Repeat("word ", 80)
	cases := []struct{ name, in, want string }{
		{"a Go MySQL DSN", "doltsquash: open " + dsn + " failed", "doltsquash: open <redacted> failed"},
		{"a NAME=value word", "doltsquash: login password=hunter2 refused", "doltsquash: login <redacted> refused"},
		{"a URL with a user and password", "doltsquash: GET https://user:pw@localhost/api failed", "doltsquash: GET <redacted> failed"},
		{"a URL without a user", "doltsquash: GET https://db.example.com/api failed", "doltsquash: GET <redacted> failed"},
		{"a token word", "doltsquash: auth with sk-ant-api03-AbCdEfGhIjKlMnOp failed", "doltsquash: auth with <redacted> failed"},
		{"a plain message", "doltsquash: the catch-up: read failed", "doltsquash: the catch-up: read failed"},
		{"a 400-character message", long, string([]rune(strings.TrimSpace(long))[:ledgerErrorLimit-3]) + "..."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSquashLedgerEntry("gt", squashTestNow, squashTestNow, doltsquash.RunResult{}, errors.New(tc.in))
			if e.Error != tc.want {
				t.Errorf("the ledger line holds error %q, want %q", e.Error, tc.want)
			}
			for _, secret := range []string{"hunter2", dsn, "user:pw@"} {
				if strings.Contains(e.Error, secret) {
					t.Errorf("the ledger line holds %q: %q", secret, e.Error)
				}
			}
		})
	}
}

// squashJoinedToken builds a GitHub-token-shaped string for the joined-token
// rows: a literal token in the source would read as a secret to a scanner, and
// the shape is all the rule looks at.
func squashJoinedToken() string {
	return "ghp_" + strings.Repeat("A1b2C3", 6)
}

// TestSquashRecordRedactsATokenJoinedToCharacters is the bead's box for the
// shapes the word pass misses: a token with a colon, comma, semicolon, dash or
// parenthesis glued to it reaches neither the ledger line nor the backup that
// archives it. The message passes through the town's land.ScrubText before the
// word pass, so every joined shape is redacted; with the scrub replaced by the
// identity these rows fail.
func TestSquashRecordRedactsATokenJoinedToCharacters(t *testing.T) {
	t.Parallel()
	tok := squashJoinedToken()
	prefix := tok[:12]
	cases := []struct{ name, in string }{
		{"after a colon", "doltsquash: err:" + tok + ":end"},
		{"between commas", "doltsquash: a," + tok + ",b"},
		{"after a semicolon", "doltsquash: a;" + tok + ";b"},
		{"after a dash", "doltsquash: x-" + tok},
		{"in parentheses", "doltsquash: (" + tok + ")"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSquashLedgerEntry("gt", squashTestNow, squashTestNow, doltsquash.RunResult{}, errors.New(tc.in))
			if strings.Contains(e.Error, tok) || strings.Contains(e.Error, prefix) {
				t.Errorf("the ledger line holds the token or its first 12 characters: %q", e.Error)
			}
			if !strings.Contains(e.Error, ledgerRedactedMarker) {
				t.Errorf("the ledger line holds no redaction marker: %q", e.Error)
			}
		})
	}
}

// squashAnthropicToken builds an Anthropic-key-shaped string for the path rows:
// built the way squashJoinedToken is, so the source holds no literal token.
func squashAnthropicToken() string {
	return "sk-ant-api03-" + strings.Repeat("Z9y8X7", 6)
}

// TestSquashLedgerRedactsAPathEmbeddedToken is the bead's box for the path
// shapes: a token inside a path keeps the word pass from finding it, because the
// word begins with "/" and the secret rule refuses a path. land.ScrubText finds
// the token at its own offset, so neither the token nor its first 12 characters
// reaches the ledger line; with the scrub replaced by the identity both rows
// fail.
func TestSquashLedgerRedactsAPathEmbeddedToken(t *testing.T) {
	t.Parallel()
	tok, key := squashJoinedToken(), squashAnthropicToken()
	cases := []struct{ name, in, token string }{
		{"a github token in a file name", "open /settings/" + tok + ".json: no such file", tok},
		{"an sk-ant key in a directory", "open /etc/" + key + "/x: permission denied", key},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSquashLedgerEntry("gt", squashTestNow, squashTestNow, doltsquash.RunResult{}, errors.New(tc.in))
			if strings.Contains(e.Error, tc.token) || strings.Contains(e.Error, tc.token[:12]) {
				t.Errorf("the ledger line holds the token or its first 12 characters: %q", e.Error)
			}
			if !strings.Contains(e.Error, ledgerRedactedMarker) {
				t.Errorf("the ledger line holds no redaction marker: %q", e.Error)
			}
		})
	}
}

// TestSquashLedgerRedactsATokenAcrossTheCut is the bead's box for a token that
// straddles the rune cut: 243 two-byte runes put the token at rune 243, so it
// spans rune ledgerErrorLimit. Redaction runs before the cut,
// so no "ghp_" prefix survives, the line is at most ledgerErrorLimit runes, and
// cutting by runes keeps it valid UTF-8. A cut taken before the scrub keeps ten
// of the token's characters, "ghp_" included, so both the prefix check and the
// window scan below fail on that line.
func TestSquashLedgerRedactsATokenAcrossTheCut(t *testing.T) {
	t.Parallel()
	tok := squashJoinedToken()
	msg := strings.Repeat("é", 243) + tok + strings.Repeat("é", 40)
	e := newSquashLedgerEntry("gt", squashTestNow, squashTestNow, doltsquash.RunResult{}, errors.New(msg))
	if strings.Contains(e.Error, "ghp_") {
		t.Errorf("the ledger line holds the token's prefix: %q", e.Error)
	}
	// A cut that keeps part of the token keeps some ten-character run of it,
	// prefix included, whatever the prefix check sees.
	for i := 0; i+10 <= len(tok); i++ {
		if window := tok[i : i+10]; strings.Contains(e.Error, window) {
			t.Errorf("the ledger line holds %q, ten characters of the token from offset %d: %q", window, i, e.Error)
			break
		}
	}
	if n := utf8.RuneCountInString(e.Error); n > ledgerErrorLimit {
		t.Errorf("the ledger line holds %d runes, want at most %d", n, ledgerErrorLimit)
	}
	if !utf8.ValidString(e.Error) {
		t.Errorf("the ledger line is not valid UTF-8: %q", e.Error)
	}
}

// TestSquashRecordClassifiesTheRunError: error_class names a deadline run
// timeout, a canceled run canceled and any other failure other, and the field is
// absent when the run had no error.
func TestSquashRecordClassifiesTheRunError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"a deadline", errors.Join(errors.New("doltsquash: the rebase stopped"), context.DeadlineExceeded), squashErrorClassTimeout},
		{"a cancellation", errors.Join(errors.New("doltsquash: the rebase stopped"), context.Canceled), squashErrorClassCanceled},
		{"another failure", errors.New("doltsquash: the rebase: read failed"), squashErrorClassOther},
		{"no error", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSquashLedgerEntry("gt", squashTestNow, squashTestNow, doltsquash.RunResult{}, tc.err)
			if e.ErrorClass != tc.want {
				t.Errorf("the ledger line holds class %q, want %q", e.ErrorClass, tc.want)
			}
			line, err := json.Marshal(e)
			if err != nil {
				t.Fatalf("the ledger line does not marshal: %v", err)
			}
			if tc.want == "" && strings.Contains(string(line), "error_class") {
				t.Errorf("a run with no error recorded an error_class: %s", line)
			}
			if tc.want != "" && !strings.Contains(string(line), `"error_class":"`+tc.want+`"`) {
				t.Errorf("the ledger line does not carry error_class %q: %s", tc.want, line)
			}
		})
	}
}

// TestSquashRecordRedactsTheFailedRunLine is the bead's end-to-end box: a failed
// run whose error quotes the connection string back writes a line that holds
// neither the DSN nor its password.
func TestSquashRecordRedactsTheFailedRunLine(t *testing.T) {
	t.Parallel()
	d, _, _ := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	const dsn = "user:hunter2@tcp(127.0.0.1:3307)/db"
	calls := 0
	scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900}},
		errors.New("doltsquash: open "+dsn+" failed"))

	d.runScheduledMaintenance()

	data, err := os.ReadFile(filepath.Join(d.config.TownRoot, "daemon", squashLedgerFile))
	if err != nil {
		t.Fatalf("reading the ledger: %v", err)
	}
	for _, secret := range []string{"hunter2", dsn} {
		if strings.Contains(string(data), secret) {
			t.Errorf("the ledger line holds %q: %q", secret, data)
		}
	}
	entries := readSquashLedger(t, d.config.TownRoot)
	if len(entries) != 1 {
		t.Fatalf("the ledger holds %d lines, want 1: %+v", len(entries), entries)
	}
	if entries[0].Error != "doltsquash: open <redacted> failed" || entries[0].ErrorClass != squashErrorClassOther {
		t.Errorf("the ledger line holds error %q classed %q, want the DSN redacted and classed %q",
			entries[0].Error, entries[0].ErrorClass, squashErrorClassOther)
	}
}

// TestSquashRecordConflictedRunNamesTheConflict: a swap that kept both branches
// is not an error, so its record says "conflict" and names the commits, which
// is what the item D9b-3 raises from it reads.
func TestSquashRecordConflictedRunNamesTheConflict(t *testing.T) {
	t.Parallel()
	d, _, _ := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	calls := 0
	conflict := doltsquash.SwapConflict{Commit: "abc123", Unpicked: []string{"abc123", "def456"}}
	scriptSquashRun(d, &calls, doltsquash.RunResult{
		Swap:    doltsquash.SwapResult{Conflict: &conflict},
		Summary: doltsquash.RunSummary{CommitsBefore: 900, CommitsAfter: 40, AfterRead: true},
	}, nil)

	d.runScheduledMaintenance()

	st, err := loadMaintenanceGCState(d.config.TownRoot)
	if err != nil {
		t.Fatalf("the run's state record does not read: %v", err)
	}
	if rec := st.Squash["gt"]; rec.Outcome != squashOutcomeConflict {
		t.Errorf("the state record holds outcome %q, want %q", rec.Outcome, squashOutcomeConflict)
	}
	entries := readSquashLedger(t, d.config.TownRoot)
	if len(entries) != 1 {
		t.Fatalf("the ledger holds %d lines, want 1: %+v", len(entries), entries)
	}
	if entries[0].Outcome != squashOutcomeConflict || entries[0].Conflict != conflict.String() {
		t.Errorf("the ledger line holds outcome %q and conflict %q, want %q and %q",
			entries[0].Outcome, entries[0].Conflict, squashOutcomeConflict, conflict.String())
	}
	if entries[0].Error != "" {
		t.Errorf("a conflicted run's line carries the error %q", entries[0].Error)
	}
}

// TestSquashRecordRefusedRunWritesNothing is the bead's second box: a run the
// marker refuses sent no statement, so it is not a run and writes neither a
// state record nor a ledger line.
func TestSquashRecordRefusedRunWritesNothing(t *testing.T) {
	t.Parallel()
	d, server, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	path := squashMarkerPath(d.config.TownRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	release, ok, err := lock.FlockTryAcquire(path)
	if err != nil {
		t.Fatalf("taking the other daemon's marker: %v", err)
	}
	if !ok {
		t.Fatal("the other daemon's marker was not free to take")
	}
	defer release()

	d.runScheduledMaintenance()

	if !strings.Contains(logs.String(), "another daemon holds the run marker") {
		t.Fatalf("the run was not refused by the marker: %q", logs.String())
	}
	// The state file already holds the archive through-date squashDueDaemon
	// seeded; what a refused run must not write is a run record.
	st, err := loadMaintenanceGCState(d.config.TownRoot)
	if err != nil {
		t.Fatalf("loading the state: %v", err)
	}
	if !st.Squash["gt"].LastRun.IsZero() {
		t.Errorf("a refused run wrote a run record: %+v", st.Squash["gt"])
	}
	if entries := readSquashLedger(t, d.config.TownRoot); len(entries) != 0 {
		t.Errorf("a refused run wrote %d ledger lines: %+v", len(entries), entries)
	}
	// The refusal is the check's, not a run's: nothing but a read was sent.
	if squashDestructiveSent(server.queries) {
		t.Errorf("a refused run sent a statement that is not a read: %q", server.queries)
	}
}

// TestSquashRecordHoldsTheNextCheckAfterAFailure: a recorded run is the
// 24-hour gate, so the check that runs an hour after a failed run does not
// start a second one even though its readings trip.
func TestSquashRecordHoldsTheNextCheckAfterAFailure(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	calls := 0
	scriptSquashRun(d, &calls, doltsquash.RunResult{}, errors.New("doltsquash: the catch-up: read failed"))

	// The first check starts the run, which fails and records its start.
	d.runScheduledMaintenance()
	if calls != 1 {
		t.Fatalf("the first check started %d runs, want 1", calls)
	}
	// An hour on, the patrol is due again; the recorded run holds the day.
	later := squashTestNow.Add(squashCheckRetryAfter + time.Minute)
	d.maint.now = func() time.Time { return later }
	d.runScheduledMaintenance()

	if calls != 1 {
		t.Errorf("a check inside the run's 24-hour gate started a second run: %d runs", calls)
	}
	if !strings.Contains(logs.String(), "the last run started 1h1m0s ago, inside the 24h gate") {
		t.Errorf("the check did not name the gate holding it: %q", logs.String())
	}
}

// TestSquashRecordEmptyStateFileFailsClosed: a state file that parses but holds
// nothing ({} or null) is as unreadable as a corrupt one: the check decides for no
// database and raises the squash:state alert (gt-u43s2r).
func TestSquashRecordEmptyStateFileFailsClosed(t *testing.T) {
	t.Parallel()
	for _, content := range []string{"{}", "null"} {
		t.Run(content, func(t *testing.T) {
			t.Parallel()
			d, _, _ := squashDueDaemon(t)
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			calls := 0
			scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
			path := maintenanceGCStatePath(d.config.TownRoot)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			d.runScheduledMaintenance()
			if calls != 0 {
				t.Fatalf("a check over a state file holding %s started %d runs, want 0", content, calls)
			}
			if open := d.notify().(*notifyfake.Recorder).OpenEscalations(squashStateAlertKey); len(open) != 1 {
				t.Fatalf("a state file holding %s left %d open %q alerts, want 1", content, len(open), squashStateAlertKey)
			}
		})
	}
}

// TestSquashRecordUnreadableStateFailsClosed is the bead's box: a state file
// the check cannot read is not "no run recorded". The check decides for no
// database, starts no run and sends no statement, raises one squash:state
// alert however many checks the file stays unreadable, and the first readable
// check clears it.
func TestSquashRecordUnreadableStateFailsClosed(t *testing.T) {
	t.Parallel()
	d, server, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	calls := 0
	scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
	path := maintenanceGCStatePath(d.config.TownRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	// The first check, then a second the retry delay makes due: the repeat
	// must not become a second alert.
	d.runScheduledMaintenance()
	later := squashTestNow.Add(squashCheckRetryAfter + time.Minute)
	d.maint.now = func() time.Time { return later }
	d.runScheduledMaintenance()

	if calls != 0 {
		t.Fatalf("a check with an unreadable state file started %d runs, want 0", calls)
	}
	if len(server.queries) != 0 {
		t.Errorf("the check sent %d statements with no run record to compare them to, want 0", len(server.queries))
	}
	if got := logs.String(); !strings.Contains(got, "the check ran no database") {
		t.Errorf("the check did not log the state file as unreadable: %q", got)
	}
	rec := d.notify().(*notifyfake.Recorder)
	if open := rec.OpenEscalations(squashStateAlertKey); len(open) != 1 {
		t.Fatalf("the checks leave %d open %q alerts, want 1: %+v", len(open), squashStateAlertKey, rec.Escalations())
	}

	// A readable state file, its one run recorded two hours back, so no
	// database is due when the next check reads it.
	if _, err := updateMaintenanceGCState(d.config.TownRoot, squashTestNow, func(st *maintenanceGCState) {
		st.Squash["gt"] = squashRunRecord{LastRun: squashTestNow, Outcome: squashOutcomeCompleted}
		// The write over the corrupt file stamped the replacement with the real
		// time, which is ahead of this test's fixed clock: this test is about a
		// readable file, so the stamp is cleared (gt-cbm58l).
		st.StateResetAt, st.StateResetCopy = time.Time{}, ""
	}); err != nil {
		t.Fatalf("writing the readable state: %v", err)
	}
	third := later.Add(squashCheckRetryAfter + time.Minute)
	d.maint.now = func() time.Time { return third }
	d.runScheduledMaintenance()

	if calls != 0 {
		t.Errorf("the readable check started %d runs although the recorded run holds the day", calls)
	}
	if open := rec.OpenEscalations(squashStateAlertKey); len(open) != 0 {
		t.Errorf("a readable state file left the %q alert open: %+v", squashStateAlertKey, open)
	}
	cleared := false
	for _, c := range rec.Clears() {
		if slices.Equal(c.Fingerprints, []string{squashStateAlertKey}) {
			cleared = true
		}
	}
	if !cleared {
		t.Errorf("the readable check did not clear %q: %+v", squashStateAlertKey, rec.Clears())
	}
}

// writeSquashStateFile writes data as the town's maintenance_state.json and
// returns its path.
func writeSquashStateFile(t *testing.T, townRoot string, data []byte) string {
	t.Helper()
	path := maintenanceGCStatePath(townRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestSquashRecordRefusesAStateFileItCannotParse is this bead's box: a state
// file that cannot be parsed is refused, left byte for byte as it is, and its
// bytes are kept in one copy beside it that a later refusal leaves standing.
func TestSquashRecordRefusesAStateFileItCannotParse(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	first := []byte("{first\n")
	path := writeSquashStateFile(t, townRoot, first)

	if err := recordSquashRun(townRoot, "gt", squashTestNow, squashOutcomeCompleted); err == nil {
		t.Fatal("recordSquashRun recorded a run over a state file it cannot parse")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, first) {
		t.Errorf("the corrupt state file was changed: %q, err %v, want %q", got, err, first)
	}
	if got, err := os.ReadFile(path + squashStateCorruptSuffix); err != nil || !bytes.Equal(got, first) {
		t.Errorf("the copy beside the state file holds %q, err %v, want %q", got, err, first)
	}

	// A later refusal over different corrupt bytes keeps the first copy.
	second := []byte("{second\n")
	writeSquashStateFile(t, townRoot, second)
	if err := recordSquashRun(townRoot, "gt", squashTestNow, squashOutcomeCompleted); err == nil {
		t.Fatal("the second refusal returned no error")
	}
	if got, err := os.ReadFile(path + squashStateCorruptSuffix); err != nil || !bytes.Equal(got, first) {
		t.Errorf("a later refusal overwrote the copy: %q, err %v, want the first refusal's %q", got, err, first)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, second) {
		t.Errorf("the state file holds %q, err %v, want the file as the refusal found it, %q", got, err, second)
	}
}

// TestSquashRecordWarnsWhenAWriteFails drives both writes at their call site: a
// record that cannot be written is a WARNING naming the file, and the run is
// still logged, so a full disk or a blocked path is never a silent loss.
func TestSquashRecordWarnsWhenAWriteFails(t *testing.T) {
	t.Parallel()
	// failOne replaces one of the real ledger's operations with a failing one.
	failOne := func(fail func(*squashLedger)) func(t *testing.T, d *Daemon) {
		return func(_ *testing.T, d *Daemon) {
			d.maint.squashLedger = func(townRoot string) squashLedger {
				l := newSquashLedger(townRoot)
				fail(&l)
				return l
			}
		}
	}
	cases := map[string]struct {
		// block is a path made a directory, so the real operation on it fails.
		block   func(townRoot string) string
		setup   func(t *testing.T, d *Daemon)
		wantLog []string
	}{
		"the state file": {
			// The check reads the state before a run starts, and a state it
			// cannot read now fails closed, so the write is made to fail under
			// the run: the path becomes a directory, which no rename writes over.
			setup: func(t *testing.T, d *Daemon) {
				if _, err := updateMaintenanceGCState(d.config.TownRoot, squashTestNow, func(*maintenanceGCState) {}); err != nil {
					t.Fatalf("writing the readable state: %v", err)
				}
				d.maint.squashRun = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
					path := maintenanceGCStatePath(d.config.TownRoot)
					if err := os.RemoveAll(path); err != nil {
						return doltsquash.RunResult{}, err
					}
					if err := os.MkdirAll(path, 0o755); err != nil {
						return doltsquash.RunResult{}, err
					}
					return doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil
				}
			},
			wantLog: []string{"cannot record the run in " + maintenanceGCStateFileName},
		},
		"the ledger path is blocked": {
			block:   func(townRoot string) string { return filepath.Join(townRoot, "daemon", squashLedgerFile) },
			wantLog: []string{"cannot write the ledger line to " + squashLedgerFile},
		},
		"the ledger line does not marshal": {
			setup: failOne(func(l *squashLedger) {
				l.marshal = func(any) ([]byte, error) { return nil, errors.New("bad record") }
			}),
			wantLog: []string{"cannot write the ledger line to " + squashLedgerFile},
		},
		"the ledger directory cannot be made": {
			setup: failOne(func(l *squashLedger) {
				l.mkdir = func(string, os.FileMode) error { return errors.New("read-only") }
			}),
			wantLog: []string{"cannot write the ledger line to " + squashLedgerFile},
		},
		"the ledger write fails": {
			setup: failOne(func(l *squashLedger) {
				l.write = func(*os.File, []byte) (int, error) { return 0, errors.New("no space left") }
			}),
			wantLog: []string{"cannot write the ledger line to " + squashLedgerFile},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, logs := squashDueDaemon(t)
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			calls := 0
			scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
			if tc.setup != nil {
				tc.setup(t, d)
			}
			if tc.block != nil {
				if err := os.MkdirAll(tc.block(d.config.TownRoot), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			d.runScheduledMaintenance()

			for _, want := range tc.wantLog {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("the failed write logged no WARNING holding %q: %q", want, logs.String())
				}
			}
			if !strings.Contains(logs.String(), "squash: gt: the run finished") {
				t.Errorf("the run was not logged after the failed write: %q", logs.String())
			}
		})
	}
}

// TestSquashItemFailedRunNamesTheFailureAndTheState is the bead's first box: a
// failed run raises one item naming the database, the failure and the recovery
// state, and the database is left where the recovery table says it is.
func TestSquashItemFailedRunNamesTheFailureAndTheState(t *testing.T) {
	t.Parallel()

	t.Run("a state no recovery row names", func(t *testing.T) {
		t.Parallel()
		d, server, escalations := squashItemDaemon(t)
		// An empty branch catalog is the state no row of the recovery table
		// names, so the run refuses to touch the database.
		server.width = 2
		server.script = func(statement string) ([][]driver.Value, bool) {
			if strings.HasPrefix(statement, "SELECT name, hash FROM dolt_branches") {
				return [][]driver.Value{}, true
			}
			return nil, false
		}

		d.runScheduledMaintenance()

		if got := len(*escalations); got != 1 {
			t.Fatalf("a failed run raised %d items, want one: %v", got, *escalations)
		}
		item := (*escalations)[0]
		for _, want := range []string{
			"squash|gt: the run failed: doltsquash: the database lists no branch at all, which no row of the recovery table names",
			"The run started 2026-11-16T12:00:00Z and finished 2026-11-16T12:00:00Z",
			squashLedgerPath(d.config.TownRoot),
			"no recovery row was applied and no step ran, so the database is as the check found it.",
		} {
			if !strings.Contains(item, want) {
				t.Errorf("the item does not hold %q: %q", want, item)
			}
		}
		// The recovery table refused the state before any step: the run sent
		// reads and no write.
		for _, q := range server.queries {
			if !strings.HasPrefix(q, "SELECT") {
				t.Errorf("a run that refused its state sent a statement that is not a read: %q", q)
			}
		}
		entries := readSquashLedger(t, d.config.TownRoot)
		if len(entries) != 1 || entries[0].Outcome != squashOutcomeFailed {
			t.Fatalf("the ledger holds %+v, want one failed line", entries)
		}
		if !strings.Contains(entries[0].Error, "the database lists no branch at all") {
			t.Errorf("the ledger line does not name the failure: %q", entries[0].Error)
		}
		rec, err := loadMaintenanceGCState(d.config.TownRoot)
		if err != nil {
			t.Fatalf("the run's state record does not read: %v", err)
		}
		if rec.Squash["gt"].Outcome != squashOutcomeFailed {
			t.Errorf("the state record holds outcome %q, want %q", rec.Squash["gt"].Outcome, squashOutcomeFailed)
		}
	})

	t.Run("the start recovered a dead run's row", func(t *testing.T) {
		t.Parallel()
		d, _, escalations := squashItemDaemon(t)
		calls := 0
		scriptSquashRun(d, &calls, doltsquash.RunResult{Recovered: &doltsquash.Recovery{
			State:   doltsquash.RecoveryBeforeSwap,
			Dropped: []string{"compact-work"},
			Reason:  "recovered a run that died before the swap: main was never renamed, 1 work branches were dropped",
		}}, errors.New("doltsquash: the catch-up: read failed"))

		d.runScheduledMaintenance()

		if calls != 1 {
			t.Fatalf("the check started %d runs, want 1", calls)
		}
		if got := len(*escalations); got != 1 {
			t.Fatalf("a failed run raised %d items, want one: %v", got, *escalations)
		}
		item := (*escalations)[0]
		for _, want := range []string{
			"the run failed: doltsquash: the catch-up: read failed",
			`the start found the database in the row "before the swap" and recovered it`,
			"main was never renamed, 1 work branches were dropped",
			"the database is in the state the recovery left it",
			squashLedgerPath(d.config.TownRoot),
		} {
			if !strings.Contains(item, want) {
				t.Errorf("the item does not hold %q: %q", want, item)
			}
		}
		if strings.Contains(item, "no recovery row was applied") {
			t.Errorf("the item reads a recovery that ran as no recovery: %q", item)
		}
	})
}

// TestSquashItemFailedRunNamesWhereTheDatabaseStands: a failure before the swap
// and one inside it leave different branches, so the item says which part of the
// recovery table the next check applies.
func TestSquashItemFailedRunNamesWhereTheDatabaseStands(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		res  doltsquash.RunResult
		want string
	}{
		"the run stopped before the swap": {
			res:  doltsquash.RunResult{Before: doltsquash.Before{Tip: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
			want: "main was never renamed",
		},
		"the run stopped in or after the swap": {
			res:  doltsquash.RunResult{Swap: doltsquash.SwapResult{SwappedTip: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
			want: "the run stopped in or after the swap, which renames main and moves the work branches",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, escalations := squashItemDaemon(t)
			calls := 0
			scriptSquashRun(d, &calls, tc.res, errors.New("doltsquash: the rebase: read failed"))

			d.runScheduledMaintenance()

			if got := len(*escalations); got != 1 {
				t.Fatalf("a failed run raised %d items, want one: %v", got, *escalations)
			}
			if item := (*escalations)[0]; !strings.Contains(item, tc.want) {
				t.Errorf("the item does not hold %q: %q", tc.want, item)
			}
		})
	}
}

// TestSquashItemASwapConflictNamesTheBranchesKept is the bead's second box: a
// swap conflict raises one item naming the branches kept beside main.
func TestSquashItemASwapConflictNamesTheBranchesKept(t *testing.T) {
	t.Parallel()
	conflict := &doltsquash.SwapConflict{
		Commit:   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Unpicked: []string{"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
		Landed:   []string{"cccccccccccccccccccccccccccccccccccccccc"},
	}
	cases := map[string]struct {
		renamedBack bool
		wantKept    string
	}{
		"the swap stands": {
			wantKept: "main-pre-squash and compact-base are kept",
		},
		"the two branches were renamed back": {
			renamedBack: true,
			wantKept:    "compact-work and compact-base are kept",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, escalations := squashItemDaemon(t)
			calls := 0
			scriptSquashRun(d, &calls, doltsquash.RunResult{
				Swap: doltsquash.SwapResult{
					SwappedTip:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					RenamedBack: tc.renamedBack,
					Conflict:    conflict,
				},
				Summary: doltsquash.RunSummary{CommitsBefore: 900, CommitsAfter: 40, AfterRead: true},
			}, nil)

			d.runScheduledMaintenance()

			if calls != 1 {
				t.Fatalf("the check started %d runs, want 1", calls)
			}
			if got := len(*escalations); got != 1 {
				t.Fatalf("a conflict raised %d items, want one: %v", got, *escalations)
			}
			item := (*escalations)[0]
			for _, want := range []string{
				"the run was escalated: the pick of " + conflict.Commit + " left conflicts",
				"cccccccccccccccccccccccccccccccccccccccc",
				tc.wantKept,
				squashLedgerPath(d.config.TownRoot),
			} {
				if !strings.Contains(item, want) {
					t.Errorf("the item does not hold %q: %q", want, item)
				}
			}
			entries := readSquashLedger(t, d.config.TownRoot)
			if len(entries) != 1 || entries[0].Outcome != squashOutcomeConflict {
				t.Errorf("the ledger holds %+v, want one conflict line", entries)
			}
		})
	}
}

// TestSquashItemCompletedRefusedAndHeldRunsRaiseNothing is the bead's third
// box: only a failed or escalated run raises an item.
func TestSquashItemCompletedRefusedAndHeldRunsRaiseNothing(t *testing.T) {
	t.Parallel()

	t.Run("a completed run", func(t *testing.T) {
		t.Parallel()
		d, _, escalations := squashItemDaemon(t)
		calls := 0
		scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{
			CommitsBefore: 900, CommitsAfter: 40, AfterRead: true,
		}}, nil)

		d.runScheduledMaintenance()

		if calls != 1 {
			t.Fatalf("the check started %d runs, want 1", calls)
		}
		if len(*escalations) != 0 {
			t.Errorf("a completed run raised an item: %v", *escalations)
		}
	})

	t.Run("a run the marker refused", func(t *testing.T) {
		t.Parallel()
		d, _, escalations := squashItemDaemon(t)
		path := squashMarkerPath(d.config.TownRoot)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		release, ok, err := lock.FlockTryAcquire(path)
		if err != nil {
			t.Fatalf("taking the other daemon's marker: %v", err)
		}
		if !ok {
			t.Fatal("the other daemon's marker was not free to take")
		}
		defer release()

		d.runScheduledMaintenance()

		if len(*escalations) != 0 {
			t.Errorf("a run refused by the marker raised an item: %v", *escalations)
		}
	})

	t.Run("a held run", func(t *testing.T) {
		t.Parallel()
		d, _, escalations := squashItemDaemon(t)
		calls := 0
		scriptSquashRun(d, &calls, doltsquash.RunResult{
			Held:      true,
			Recovered: &doltsquash.Recovery{State: doltsquash.RecoverySwappedKept, Kept: []string{"main-pre-squash"}, Reason: "kept the new main: the swap stands"},
		}, nil)

		d.runScheduledMaintenance()

		if calls != 1 {
			t.Fatalf("the check started %d runs, want 1", calls)
		}
		if len(*escalations) != 0 {
			t.Errorf("a held run raised an item: %v", *escalations)
		}
	})
}

// TestSquashRecoverSeamDefaultCallsRecoverOnlyWithTheCut is the bead's first
// box: the default recovery seam recovers through doltsquash.RecoverOnly with
// the cut now minus keep_days, and that cut reaches the statements the recovery
// sends. The catalog holds a dead run's compact-work branch, so the recovery
// reads main's commits after the cut before it drops the branch.
func TestSquashRecoverSeamDefaultCallsRecoverOnlyWithTheCut(t *testing.T) {
	t.Parallel()
	d, server, _, _ := squashTickDaemon(t, squashEnabled())
	d.maint.squashRecover = nil // the default seam is what this test drives
	const mainTip = "0123456789abcdefghijklmnopqrstuv"
	const workTip = "vutsrqponmlkjihgfedcba9876543210"
	catalogReads := 0
	server.width = 2 // a catalog record is a name and a tip
	server.script = func(statement string) ([][]driver.Value, bool) {
		switch {
		case strings.Contains(statement, "dolt_branches"):
			// The first read sees the dead run's work branch; the read after
			// the drop sees main alone.
			catalogReads++
			if catalogReads == 1 {
				return [][]driver.Value{{"compact-work", workTip}, {"main", mainTip}}, true
			}
			return [][]driver.Value{{"main", mainTip}}, true
		case strings.Contains(statement, "author_date >"):
			return [][]driver.Value{}, true
		}
		return nil, false
	}
	settings := &agentconfig.SquashSettings{KeepDays: 14, MaxRuntime: time.Minute}

	rec, err := d.maintenance().squashRecover(context.Background(), d, "gt", squashTestNow, settings)
	if err != nil {
		t.Fatalf("the default recovery seam: %v", err)
	}
	if rec == nil || !slices.Contains(rec.Dropped, "compact-work") {
		t.Fatalf("the default recovery seam dropped %+v, want the dead run's compact-work", rec)
	}
	wantCut := squashTestNow.AddDate(0, 0, -14).Format("2006-01-02 15:04:05")
	if !slices.ContainsFunc(server.queries, func(q string) bool { return strings.Contains(q, wantCut) }) {
		t.Errorf("no statement carries the cut %s (now minus keep_days); statements: %q", wantCut, server.queries)
	}
}

// TestSquashRecoverSeamRefusesAConnectionThatDoesNotOpen is the refusal row for
// the default recovery seam: a connection that does not open returns an error
// naming the database and sends no statement, so no branch is read or dropped.
func TestSquashRecoverSeamRefusesAConnectionThatDoesNotOpen(t *testing.T) {
	t.Parallel()
	d, server, _, _ := squashTickDaemon(t, squashEnabled())
	d.maint.squashRecover = nil // the default seam is what this test drives
	d.maint.squashOpenDB = func(string) (*sql.DB, error) { return nil, errors.New("no route to the server") }
	settings := &agentconfig.SquashSettings{KeepDays: 14, MaxRuntime: time.Minute}

	rec, err := d.maintenance().squashRecover(context.Background(), d, "gt", squashTestNow, settings)
	if err == nil || !strings.Contains(err.Error(), "gt") {
		t.Fatalf("the recovery over an unopened connection returned (%+v, %v), want an error naming gt", rec, err)
	}
	if rec != nil {
		t.Errorf("the recovery over an unopened connection returned %+v, want no recovery", rec)
	}
	if len(server.queries) != 0 {
		t.Errorf("the recovery sent %d statements over an unopened connection, want none: %q", len(server.queries), server.queries)
	}
}

// TestSquashRecoverDatabaseRefusesNilSettings is the refusal row for the default
// recovery seam's nil guard: a nil settings block returns an error naming the
// database, opens no connection and sends no statement. Without the guard the
// seam dereferences the nil block before it opens anything, so the test panics.
func TestSquashRecoverDatabaseRefusesNilSettings(t *testing.T) {
	t.Parallel()
	d, server, _, _ := squashTickDaemon(t, squashEnabled())
	d.maint.squashRecover = nil // the default seam is what this test drives
	opened := 0
	d.maint.squashOpenDB = func(string) (*sql.DB, error) {
		opened++
		return nil, errors.New("a connection was opened")
	}

	rec, err := d.maintenance().squashRecover(context.Background(), d, "gt", squashTestNow, nil)
	if err == nil || !strings.Contains(err.Error(), "gt") {
		t.Fatalf("the recovery with nil settings returned (%+v, %v), want an error naming gt", rec, err)
	}
	if rec != nil {
		t.Errorf("the recovery with nil settings returned %+v, want no recovery", rec)
	}
	if opened != 0 {
		t.Errorf("the recovery with nil settings opened %d connections, want none", opened)
	}
	if len(server.queries) != 0 {
		t.Errorf("the recovery with nil settings sent %d statements, want none: %q", len(server.queries), server.queries)
	}
}

// TestSquashCheckRecoversAfterAFailedRunInsideTheGate: a database whose last
// recorded run failed two hours ago is held by the 24-hour gate, and no threshold
// trips, so the check never reaches its run. The recovery seam is still called
// for it, with the database, the check's clock and the squash settings, because
// a failed run can leave a database with no main that only a recovery repairs
// (gt-ngculo).
func TestSquashCheckRecoversAfterAFailedRunInsideTheGate(t *testing.T) {
	t.Parallel()
	d, _, _, _ := squashTickDaemon(t, squashEnabled())
	root := squashBackupRoot(t, d)
	writeSquashBackup(t, root, squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	if err := recordSquashRun(d.config.TownRoot, "gt", squashTestNow.Add(-2*time.Hour), squashOutcomeFailed); err != nil {
		t.Fatal(err)
	}
	type call struct {
		db       string
		now      time.Time
		keepDays int
	}
	var recovered []call
	d.maint.squashRecover = func(_ context.Context, _ *Daemon, db string, now time.Time, settings *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
		recovered = append(recovered, call{db, now, settings.KeepDays})
		return nil, nil
	}
	d.maint.squashRun = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
		t.Error("the run was started for a database inside its 24-hour gate")
		return doltsquash.RunResult{}, nil
	}

	d.runScheduledMaintenance()

	want := []call{{"gt", squashTestNow, agentconfig.DefaultSquashKeepDays}}
	if !slices.Equal(recovered, want) {
		t.Errorf("the recovery seam was called %+v, want %+v: once for gt, with the check's clock", recovered, want)
	}
}

// TestSquashCheckLogsTheRecovery: when the recovery seam returns a Recovery that
// dropped or kept a branch the check logs it with the database, the state the
// recovery found, the branches it dropped and the ones it kept (gt-oym2v2). The
// line is the one place an operator reads that a dead run's branches were
// touched.
func TestSquashCheckLogsTheRecovery(t *testing.T) {
	t.Parallel()
	d, _, _, logs := squashTickDaemon(t, squashEnabled())
	root := squashBackupRoot(t, d)
	writeSquashBackup(t, root, squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	d.maint.squashRecover = func(context.Context, *Daemon, string, time.Time, *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
		return &doltsquash.Recovery{
			State:   doltsquash.RecoveryFirstRename,
			Dropped: []string{"compact-work", "compact-base"},
			Kept:    []string{"main-pre-squash"},
			Reason:  "main was put back",
		}, nil
	}

	d.runScheduledMaintenance()

	got := logs.String()
	for _, want := range []string{
		"squash: gt: recovered a dead run",
		string(doltsquash.RecoveryFirstRename),
		"dropped compact-work, compact-base",
		"kept main-pre-squash",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the recovery's log line lacks %q:\n%s", want, got)
		}
	}
}

// TestSquashRecordRecoveryLineOnlyWhenSomethingWasDroppedOrKept: the dead-run
// line names the recovery's work, so the check writes it only when the Recovery
// dropped or kept a branch; a Recovery that changed no branch did no work, and
// the line would claim an action it never took (gt-6f9e8i).
func TestSquashRecordRecoveryLineOnlyWhenSomethingWasDroppedOrKept(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		rec     *doltsquash.Recovery
		wantLog bool
	}{
		{
			name:    "a recovery that dropped a branch",
			rec:     &doltsquash.Recovery{State: doltsquash.RecoveryBeforeSwap, Dropped: []string{"compact-work"}, Reason: "the work branch was dropped"},
			wantLog: true,
		},
		{
			name:    "a recovery that kept a branch",
			rec:     &doltsquash.Recovery{State: doltsquash.RecoverySwappedKept, Kept: []string{"main-pre-squash"}, Reason: "the swap stands"},
			wantLog: true,
		},
		{
			name:    "a recovery that changed no branch",
			rec:     &doltsquash.Recovery{State: doltsquash.RecoverySwappedKept},
			wantLog: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, _, logs := squashTickDaemon(t, squashEnabled())
			root := squashBackupRoot(t, d)
			writeSquashBackup(t, root, squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			d.maint.squashRecover = func(context.Context, *Daemon, string, time.Time, *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
				return tc.rec, nil
			}

			d.runScheduledMaintenance()

			if got := strings.Contains(logs.String(), "recovered a dead run"); got != tc.wantLog {
				t.Errorf("the check logged the dead-run line %t, want %t:\n%s", got, tc.wantLog, logs.String())
			}
		})
	}
}

// TestSquashCheckSkipsRecoveryOnAHeldMarker: a live run holds the town's run
// marker, so the recovery seam returns doltsquash.ErrRunMarkerHeld. The check
// logs that once, sends no statement for the database — the readings and Decide
// would only end at the same marker — and is due again after the retry delay
// rather than for a day, the way a run refused by the marker is.
func TestSquashCheckSkipsRecoveryOnAHeldMarker(t *testing.T) {
	t.Parallel()
	d, server, _, logs := squashTickDaemon(t, squashEnabled())
	d.maint.squashRecover = func(context.Context, *Daemon, string, time.Time, *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
		return nil, fmt.Errorf("doltsquash: the recovery's run marker: %w", doltsquash.ErrRunMarkerHeld)
	}
	d.maint.squashRun = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
		t.Error("the run was started while another daemon held the marker")
		return doltsquash.RunResult{}, nil
	}

	d.runScheduledMaintenance()

	got := logs.String()
	if !strings.Contains(got, "squash: gt: another daemon holds the run marker — skipping the recovery and this check") {
		t.Errorf("the check did not skip the recovery on a held marker: %q", got)
	}
	if lines := strings.Count(got, "another daemon holds the run marker"); lines != 1 {
		t.Errorf("the held marker was logged %d times, want one line: %q", lines, got)
	}
	if len(server.queries) != 0 {
		t.Errorf("the check sent %d statements after a held-marker recovery, want none: %q", len(server.queries), server.queries)
	}
	if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter+time.Minute), squashCheckInterval); !due.due {
		t.Error("a held-marker recovery set the daily gate: the check is not due again after the retry delay")
	}
}

// TestSquashCheckRecoveryErrorMarksUndecided is the bead's first box: a
// RecoverOnly error other than a held marker marks the check undecided and logs
// the failure, and the database is skipped — the readings and Decide must not
// run over a catalog the recovery could not settle. A backup a night keeps is
// written, so the readings would be readable and the check would record its
// completion if it got past the recovery. The check is due again after the
// retry delay rather than for a day.
func TestSquashCheckRecoveryErrorMarksUndecided(t *testing.T) {
	t.Parallel()
	d, server, _, logs := squashTickDaemon(t, squashEnabled())
	root := squashBackupRoot(t, d)
	writeSquashBackup(t, root, squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	d.maint.squashRecover = func(context.Context, *Daemon, string, time.Time, *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
		return nil, errors.New("the recovery could not drop compact-work")
	}
	d.maint.squashRun = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
		t.Error("the run was started after the recovery failed")
		return doltsquash.RunResult{}, nil
	}

	d.runScheduledMaintenance()

	got := logs.String()
	if !strings.Contains(got, "squash: WARNING: gt: the recovery failed: the recovery could not drop compact-work — the check did not decide") {
		t.Errorf("the recovery's error was not logged as an undecided check: %q", got)
	}
	if len(server.queries) != 0 {
		t.Errorf("the check sent %d statements after the recovery failed, want none: %q", len(server.queries), server.queries)
	}
	if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter-time.Minute), squashCheckInterval); due.due {
		t.Error("the check was due again before the retry delay")
	}
	if due := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), squashTestNow.Add(squashCheckRetryAfter+time.Minute), squashCheckInterval); !due.due {
		t.Error("a recovery error set the daily gate: the check is not due again after the retry delay")
	}
}

// TestSquashCheckRecoveryIsRecordedInTheLedger is the bead's boxes: a recovery
// that did something writes one ledger line with outcome recovered, naming the
// database, the state it found and what it did; a clean catalog and a held
// marker write no line; and a recovery writes no run record, so the database's
// 24-hour gate is still its last run's.
func TestSquashCheckRecoveryIsRecordedInTheLedger(t *testing.T) {
	t.Parallel()

	t.Run("a recovery that dropped branches writes one line", func(t *testing.T) {
		t.Parallel()
		d, _, _, _ := squashTickDaemon(t, squashEnabled())
		writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
		rec := &doltsquash.Recovery{
			State:   doltsquash.RecoveryFirstRename,
			Dropped: []string{"compact-work"},
			Kept:    []string{"main-pre-squash"},
			Reason:  "recovered a run that died between the swap's two renames: main-pre-squash is main again at 0123456, 1 work branch was dropped; kept main-pre-squash, which holds abcdef0, newer than the cut and not on main",
		}
		d.maint.squashRecover = func(context.Context, *Daemon, string, time.Time, *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
			return rec, nil
		}

		d.runScheduledMaintenance()

		entries := readSquashLedger(t, d.config.TownRoot)
		if len(entries) != 1 {
			t.Fatalf("the ledger holds %d lines, want one recovery line: %+v", len(entries), entries)
		}
		e := entries[0]
		if e.DB != "gt" || e.Outcome != "recovered" {
			t.Errorf("the ledger line names %q with outcome %q, want gt recovered", e.DB, e.Outcome)
		}
		if e.Recovered != string(doltsquash.RecoveryFirstRename) {
			t.Errorf("the ledger line holds state %q, want %q", e.Recovered, doltsquash.RecoveryFirstRename)
		}
		if !slices.Equal(e.Dropped, rec.Dropped) || !slices.Equal(e.Kept, rec.Kept) {
			t.Errorf("the ledger line holds dropped %q and kept %q, want the recovery's %q and %q", e.Dropped, e.Kept, rec.Dropped, rec.Kept)
		}
		if e.Reason != rec.Reason {
			t.Errorf("the ledger line holds reason %q, want the recovery's %q", e.Reason, rec.Reason)
		}
		if !e.Started.IsZero() || !e.Finished.IsZero() {
			t.Errorf("a recovery line carries run times %v to %v, want none", e.Started, e.Finished)
		}
		st, err := loadMaintenanceGCState(d.config.TownRoot)
		if err != nil {
			t.Fatalf("reading the state: %v", err)
		}
		if got, ok := st.Squash["gt"]; ok {
			t.Errorf("the recovery wrote the run record %+v, so the 24-hour gate moved", got)
		}
	})

	t.Run("a clean catalog writes no line", func(t *testing.T) {
		t.Parallel()
		d, _, _, _ := squashTickDaemon(t, squashEnabled())
		writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
		// The daemon's seam returns no recovery, as it does for a clean catalog.
		d.runScheduledMaintenance()

		if entries := readSquashLedger(t, d.config.TownRoot); len(entries) != 0 {
			t.Errorf("a clean catalog wrote %d ledger lines, want none: %+v", len(entries), entries)
		}
	})

	t.Run("a held marker writes no line", func(t *testing.T) {
		t.Parallel()
		d, _, _, _ := squashTickDaemon(t, squashEnabled())
		d.maint.squashRecover = func(context.Context, *Daemon, string, time.Time, *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
			return nil, fmt.Errorf("doltsquash: the recovery's run marker: %w", doltsquash.ErrRunMarkerHeld)
		}

		d.runScheduledMaintenance()

		if entries := readSquashLedger(t, d.config.TownRoot); len(entries) != 0 {
			t.Errorf("a held marker wrote %d ledger lines, want none: %+v", len(entries), entries)
		}
	})

	t.Run("a recovery line that cannot be written is a WARNING", func(t *testing.T) {
		t.Parallel()
		d, _, _, logs := squashTickDaemon(t, squashEnabled())
		writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
		d.maint.squashRecover = func(context.Context, *Daemon, string, time.Time, *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
			return &doltsquash.Recovery{State: doltsquash.RecoveryBeforeSwap, Dropped: []string{"compact-work"}}, nil
		}
		d.maint.squashLedger = func(townRoot string) squashLedger {
			l := newSquashLedger(townRoot)
			l.write = func(*os.File, []byte) (int, error) { return 0, errors.New("no space left") }
			return l
		}

		d.runScheduledMaintenance()

		if got := logs.String(); !strings.Contains(got, "cannot write the ledger line to "+squashLedgerFile) {
			t.Errorf("the failed recovery write logged no WARNING: %q", got)
		}
	})
}

// TestSquashCheckKeptBranchRaisesTheItem: a recovery that left a branch beside
// main raises one item, as a failed run does, naming the database and the state
// the recovery found; a complete recovery, and one that only dropped branches,
// raise none (gt-jkiolb).
func TestSquashCheckKeptBranchRaisesTheItem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		rec   *doltsquash.Recovery
		raise bool
	}{
		{
			name: "a recovery that kept a branch raises the item",
			rec: &doltsquash.Recovery{
				State:   doltsquash.RecoveryFirstRename,
				Dropped: []string{"compact-work"},
				Kept:    []string{"main-pre-squash"},
				Reason:  "recovered a run that died between the swap's two renames",
			},
			raise: true,
		},
		{
			name: "a swap with commits the new main lacks raises the item",
			rec: &doltsquash.Recovery{
				State:      doltsquash.RecoverySwappedKept,
				Kept:       []string{"main-pre-squash", "compact-base"},
				Unreplayed: []string{"2026-11-15 fix: a commit only the old main holds"},
				Reason:     "the swap stands, and the old main holds a commit the new main does not",
			},
			raise: true,
		},
		{
			name: "a complete swap raises none",
			rec: &doltsquash.Recovery{
				State:   doltsquash.RecoverySwappedKept,
				Dropped: []string{"compact-work"},
				Kept:    []string{"main-pre-squash"},
				Reason:  "the swap stands, and the new main holds every commit the old main has",
			},
			raise: false,
		},
		{
			name: "a recovery that only dropped branches raises none",
			rec: &doltsquash.Recovery{
				State:   doltsquash.RecoveryBeforeSwap,
				Dropped: []string{"compact-work"},
				Reason:  "recovered a run that died before the swap",
			},
			raise: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, escalations, _ := squashTickDaemon(t, squashEnabled())
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			d.maint.squashRecover = func(context.Context, *Daemon, string, time.Time, *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
				return tc.rec, nil
			}

			d.runScheduledMaintenance()

			if !tc.raise {
				if len(*escalations) != 0 {
					t.Errorf("the recovery raised %d items, want none: %q", len(*escalations), *escalations)
				}
				return
			}
			if len(*escalations) != 1 {
				t.Fatalf("the recovery raised %d items, want one: %q", len(*escalations), *escalations)
			}
			source, message, _ := strings.Cut((*escalations)[0], "|")
			if source != squashAlertSource {
				t.Errorf("the item's source is %q, want %q", source, squashAlertSource)
			}
			wantFirst := "gt: the recovery kept a branch: " + string(tc.rec.State)
			if first, _, _ := strings.Cut(message, "\n"); first != wantFirst {
				t.Errorf("the item's first line is %q, want %q", first, wantFirst)
			}
			if !strings.Contains(message, squashLedgerPath(d.config.TownRoot)) {
				t.Errorf("the item does not name the ledger %s: %q", squashLedgerPath(d.config.TownRoot), message)
			}
		})
	}
}

// TestSquashCheckRecoverErrorRaisesTheItem: a recovery that errors raises one
// item, as a failed run does, naming the database and the error and where the
// ledger is; a clean catalog and a held marker raise none (gt-p6b9cw).
func TestSquashCheckRecoverErrorRaisesTheItem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		err   error
		raise bool
	}{
		{
			name:  "a recovery error raises the item",
			err:   errors.New("the recovery could not drop compact-work"),
			raise: true,
		},
		{
			name: "a clean catalog raises none",
		},
		{
			name: "a held marker raises none",
			err:  doltsquash.ErrRunMarkerHeld,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, escalations, _ := squashTickDaemon(t, squashEnabled())
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			d.maint.squashRecover = func(context.Context, *Daemon, string, time.Time, *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
				return nil, tc.err
			}

			d.runScheduledMaintenance()

			if !tc.raise {
				if len(*escalations) != 0 {
					t.Errorf("the check raised %d items, want none: %q", len(*escalations), *escalations)
				}
				return
			}
			if len(*escalations) != 1 {
				t.Fatalf("the check raised %d items, want one: %q", len(*escalations), *escalations)
			}
			source, message, _ := strings.Cut((*escalations)[0], "|")
			if source != squashAlertSource {
				t.Errorf("the item's source is %q, want %q", source, squashAlertSource)
			}
			wantFirst := "gt: the recovery failed: the recovery could not drop compact-work"
			if first, _, _ := strings.Cut(message, "\n"); first != wantFirst {
				t.Errorf("the item's first line is %q, want %q", first, wantFirst)
			}
			if !strings.Contains(message, squashLedgerPath(d.config.TownRoot)) {
				t.Errorf("the item does not name the ledger %s: %q", squashLedgerPath(d.config.TownRoot), message)
			}
		})
	}
}

// squashFakeServer answers the check's statements without a server: the commit
// count statement returns count, and every other statement one row of rowValue
// ("1" unless a case sets it).
type squashFakeServer struct {
	queries      []string
	queryErr     error
	count        string
	countRecords int
	rowValue     driver.Value
	nextErr      error
	// width is the column count of a branch catalog read (a statement naming
	// dolt_branches; a catalog record holds a name and a tip, so 2). Every other
	// statement answers one column, and an unset width (0) is one column too.
	width int
	// script answers a statement a case names; no match falls back to rowsFor,
	// so a case can send a branch catalog the built answer never holds.
	script func(statement string) ([][]driver.Value, bool)
}

// rowsFor is the result of one statement.
func (s *squashFakeServer) rowsFor(statement string) [][]driver.Value {
	if s.script != nil {
		if rows, ok := s.script(statement); ok {
			return rows
		}
	}
	if statement != squashMainCommitsSQL {
		value := s.rowValue
		if value == nil {
			value = "1"
		}
		return [][]driver.Value{{value}}
	}
	records := s.countRecords
	if records == 0 {
		records = 1
	}
	rows := make([][]driver.Value, records)
	for i := range rows {
		rows[i] = []driver.Value{s.count}
	}
	return rows
}

// squashFakeConnector opens the fake connection for the pool sql.OpenDB builds.
type squashFakeConnector struct{ server *squashFakeServer }

func (c squashFakeConnector) Connect(context.Context) (driver.Conn, error) {
	return squashFakeConn{server: c.server}, nil
}

func (c squashFakeConnector) Driver() driver.Driver {
	return squashFakeDriver{server: c.server}
}

type squashFakeDriver struct{ server *squashFakeServer }

func (d squashFakeDriver) Open(string) (driver.Conn, error) {
	return squashFakeConn{server: d.server}, nil
}

type squashFakeConn struct{ server *squashFakeServer }

func (c squashFakeConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("squash fake: prepare is not used")
}

func (c squashFakeConn) Close() error { return nil }

func (c squashFakeConn) Begin() (driver.Tx, error) {
	return nil, errors.New("squash fake: transactions are not used")
}

func (c squashFakeConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.server.queries = append(c.server.queries, query)
	if c.server.queryErr != nil {
		return nil, c.server.queryErr
	}
	width := 1
	if c.server.width > 0 && strings.Contains(query, "dolt_branches") {
		width = c.server.width
	}
	return &squashFakeRows{rows: c.server.rowsFor(query), width: width, nextErr: c.server.nextErr}, nil
}

type squashFakeRows struct {
	rows    [][]driver.Value
	width   int
	n       int
	nextErr error
}

// Columns is width wide, as the server set it for this statement.
func (r *squashFakeRows) Columns() []string {
	return make([]string, r.width)
}

func (r *squashFakeRows) Close() error { return nil }

func (r *squashFakeRows) Next(dest []driver.Value) error {
	if r.n >= len(r.rows) {
		if r.nextErr != nil {
			return r.nextErr
		}
		return io.EOF
	}
	copy(dest, r.rows[r.n])
	r.n++
	return nil
}

// The fake must implement the interfaces database/sql reaches for, or a query
// would fail for a reason other than the one a case is testing.
var (
	_ driver.QueryerContext = squashFakeConn{}
	_ driver.Connector      = squashFakeConnector{}
)

// resetState writes the state a gc write over an unreadable file leaves: the
// replacement stamp and where the old bytes were kept, and the squash record db
// holds when it holds one (gt-cbm58l).
func resetState(t *testing.T, d *Daemon, stamp time.Time, copyPath string, record time.Time) {
	t.Helper()
	if _, err := updateMaintenanceGCState(d.config.TownRoot, squashTestNow, func(st *maintenanceGCState) {
		st.StateResetAt, st.StateResetCopy = stamp, copyPath
		if !record.IsZero() {
			st.Squash["gt"] = squashRunRecord{LastRun: record, Outcome: squashOutcomeCompleted}
		}
	}); err != nil {
		t.Fatalf("writing the reset state: %v", err)
	}
}

// TestSquashCheckHoldsTheGateAfterAStateReset: for 24 hours after a state reset
// every database's gate is held (its squash records are gone), with one
// squash:state-reset alert over any number of checks; after the day a due
// database squashes and the alert clears; a stamp in the future is a fault, not
// a hold (gt-cbm58l).
func TestSquashCheckHoldsTheGateAfterAStateReset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		stamp      time.Duration // from the check's now; zero is no stamp
		record     time.Duration // the database's own record from now; zero is none
		wantRuns   int
		wantReset  int // open squash:state-reset alerts after two checks
		wantFaulty int // open squash:state alerts
	}{
		{"within the day no database squashes and the alert stands once", -2 * time.Hour, 0, 0, 1, 0},
		{"a database record later than the stamp keeps the gate shut", -23 * time.Hour, -time.Hour, 0, 1, 0},
		{"a minute before the day is out the gate still holds", -23*time.Hour - 59*time.Minute, 0, 0, 1, 0},
		{"a minute past the day the hold has ended", -24*time.Hour - time.Minute, 0, 1, 0, 0},
		{"25 hours after the stamp a due database squashes and no alert is open", -25 * time.Hour, 0, 1, 0, 0},
		{"no stamp changes nothing", 0, 0, 1, 0, 0},
		{"a stamp 30 seconds ahead still holds every database (a last run after now would open the gate)", 30 * time.Second, 0, 0, 1, 0},
		{"a stamp a year ahead is a fault, not a hold", 365 * 24 * time.Hour, 0, 0, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := squashDueDaemon(t)
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			calls := 0
			scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
			var stamp, record time.Time
			if tc.stamp != 0 {
				stamp = squashTestNow.Add(tc.stamp)
			}
			if tc.record != 0 {
				record = squashTestNow.Add(tc.record)
			}
			if !stamp.IsZero() {
				resetState(t, d, stamp, maintenanceGCStatePath(d.config.TownRoot)+squashStateCorruptSuffix, record)
			}

			d.runScheduledMaintenance()
			d.maint.now = func() time.Time { return squashTestNow.Add(squashCheckRetryAfter + time.Minute) }
			d.runScheduledMaintenance()

			if calls != tc.wantRuns {
				t.Errorf("the checks started %d runs, want %d", calls, tc.wantRuns)
			}
			rec := d.notify().(*notifyfake.Recorder)
			if got := len(rec.OpenEscalations(squashStateResetAlertKey)); got != tc.wantReset {
				t.Errorf("open %q alerts = %d, want %d", squashStateResetAlertKey, got, tc.wantReset)
			}
			if got := len(rec.OpenEscalations(squashStateAlertKey)); got != tc.wantFaulty {
				t.Errorf("open %q alerts = %d, want %d", squashStateAlertKey, got, tc.wantFaulty)
			}
		})
	}
}

// TestSquashStateResetAlertNamesNoContent: the alert names the stamp and the
// copy's path (or why it was not kept) and nothing from the files.
func TestSquashStateResetAlertNamesNoContent(t *testing.T) {
	t.Parallel()
	d, _, _ := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	stamp := squashTestNow.Add(-2 * time.Hour)
	copyPath := maintenanceGCStatePath(d.config.TownRoot) + squashStateCorruptSuffix
	token := "AK" + "IA" + strings.Repeat("Q", 16)
	if err := os.MkdirAll(filepath.Dir(copyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copyPath, []byte(`{"squash":{"gt":{"outcome":"`+token+`"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	resetState(t, d, stamp, copyPath, time.Time{})

	d.runScheduledMaintenance()

	open := d.notify().(*notifyfake.Recorder).OpenEscalations(squashStateResetAlertKey)
	if len(open) != 1 {
		t.Fatalf("open %q alerts = %d, want 1", squashStateResetAlertKey, len(open))
	}
	text := fmt.Sprintf("%+v", open[0])
	if !strings.Contains(text, stamp.UTC().Format(time.RFC3339)) || !strings.Contains(text, copyPath) || strings.Contains(text, token) {
		t.Errorf("the alert = %s, want the stamp %s and the copy %s and none of the file's contents", text, stamp.UTC().Format(time.RFC3339), copyPath)
	}
}

// TestSquashStateResetAlertClearsAfterTheDay: the alert a held gate raised is
// cleared by the first check past the day, and that check squashes a due database.
func TestSquashStateResetAlertClearsAfterTheDay(t *testing.T) {
	t.Parallel()
	d, _, _ := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	calls := 0
	scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
	resetState(t, d, squashTestNow.Add(-23*time.Hour-50*time.Minute), "kept", time.Time{})
	rec := d.notify().(*notifyfake.Recorder)

	d.runScheduledMaintenance()
	if calls != 0 || len(rec.OpenEscalations(squashStateResetAlertKey)) != 1 {
		t.Fatalf("inside the day: %d runs and %d open alerts, want 0 and 1", calls, len(rec.OpenEscalations(squashStateResetAlertKey)))
	}
	// No check runs between the two: a decided check is next due a full interval
	// later, so the alert stands past the end of the hold until that check, up to
	// one interval past the day.
	later := squashTestNow.Add(squashCheckInterval + time.Minute)
	d.maint.now = func() time.Time { return later }
	writeSquashBackup(t, squashBackupRoot(t, d), later.Add(-6*time.Hour), later.Add(-6*time.Hour+7*time.Second), 1<<20)
	seedSquashArchiveThrough(t, d, later.Add(-time.Hour))
	d.runScheduledMaintenance()

	if calls != 1 || len(rec.OpenEscalations(squashStateResetAlertKey)) != 0 {
		t.Errorf("past the day: %d runs and %d open alerts, want 1 and 0", calls, len(rec.OpenEscalations(squashStateResetAlertKey)))
	}
}

// TestSquashFaultClearsTheResetAlert: a stamp that turns out to be ahead of the
// clock is a fault the squash:state alert reports, and an open squash:state-reset
// alert of an earlier check does not stand beside it saying the opposite
// (gt-cbm58l).
func TestSquashFaultClearsTheResetAlert(t *testing.T) {
	t.Parallel()
	d, _, _ := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	calls := 0
	scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
	resetState(t, d, squashTestNow.Add(-time.Hour), "kept", time.Time{})
	rec := d.notify().(*notifyfake.Recorder)

	d.runScheduledMaintenance()
	if len(rec.OpenEscalations(squashStateResetAlertKey)) != 1 {
		t.Fatalf("held check: %d open reset alerts, want 1", len(rec.OpenEscalations(squashStateResetAlertKey)))
	}
	later := squashTestNow.Add(squashCheckInterval + time.Minute)
	resetState(t, d, later.Add(365*24*time.Hour), "kept", time.Time{})
	d.maint.now = func() time.Time { return later }
	d.runScheduledMaintenance()

	if got := len(rec.OpenEscalations(squashStateAlertKey)); got != 1 {
		t.Errorf("open %q alerts = %d, want the fault", squashStateAlertKey, got)
	}
	if got := len(rec.OpenEscalations(squashStateResetAlertKey)); got != 0 {
		t.Errorf("open %q alerts = %d beside the fault, want 0", squashStateResetAlertKey, got)
	}
}

// TestSquashStampToleranceIsOneMinute: one check, a stamp this far ahead of its
// clock: up to and including one minute it is a hold, past it a fault that runs
// no database and raises squash:state until the stamp is repaired or removed,
// never a hold counted from that date (a corrupt stamp fails closed) (gt-cbm58l).
func TestSquashStampToleranceIsOneMinute(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		ahead  time.Duration
		fault  int
		holdAl int
	}{
		{"exactly at the tolerance is a hold", time.Minute, 0, 1},
		{"90 seconds ahead is a fault", 90 * time.Second, 1, 0},
		{"5 minutes ahead is a fault", 5 * time.Minute, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := squashDueDaemon(t)
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			calls := 0
			scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
			resetState(t, d, squashTestNow.Add(tc.ahead), "kept", time.Time{})
			rec := d.notify().(*notifyfake.Recorder)

			d.runScheduledMaintenance()

			if calls != 0 {
				t.Errorf("the check started %d runs, want none", calls)
			}
			if got := len(rec.OpenEscalations(squashStateAlertKey)); got != tc.fault {
				t.Errorf("open %q alerts = %d, want %d", squashStateAlertKey, got, tc.fault)
			}
			if got := len(rec.OpenEscalations(squashStateResetAlertKey)); got != tc.holdAl {
				t.Errorf("open %q alerts = %d, want %d", squashStateResetAlertKey, got, tc.holdAl)
			}
		})
	}
}

// TestSquashResetHoldDatesFromTheNewerInstant: while a state reset holds the
// gate, a database's last run is the later of its own record and the stamp. The
// gate itself holds either way for the day, so the instant that gated shows in
// the check's log line: "started 1h0m0s ago" is the record, "20h0m0s ago" the
// stamp (gt-n0oake).
func TestSquashResetHoldDatesFromTheNewerInstant(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stamp  time.Duration // from now
		record time.Duration // from now; zero is none
		want   string
	}{
		{"a record newer than the stamp gates on the record", -20 * time.Hour, -time.Hour, "last run started 1h0m0s ago"},
		{"a record older than the stamp gates on the stamp", -2 * time.Hour, -30 * time.Hour, "last run started 2h0m0s ago"},
		{"no record gates on the stamp", -5 * time.Hour, 0, "last run started 5h0m0s ago"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, logs := squashDueDaemon(t)
			writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
			calls := 0
			scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
			var record time.Time
			if tc.record != 0 {
				record = squashTestNow.Add(tc.record)
			}
			resetState(t, d, squashTestNow.Add(tc.stamp), "kept", record)

			d.runScheduledMaintenance()

			if calls != 0 {
				t.Errorf("the check started %d runs inside the hold, want none", calls)
			}
			if !strings.Contains(logs.String(), tc.want) {
				t.Errorf("the check's log lacks %q: %q", tc.want, logs.String())
			}
		})
	}
}

// TestSquashCheckRunsNothingOnAFutureRecord: a squash record whose last run is
// ahead of the check's clock opens no gate: the check runs no database and
// says it did not decide (gt-5eicg2).
func TestSquashCheckRunsNothingOnAFutureRecord(t *testing.T) {
	t.Parallel()
	d, _, logs := squashDueDaemon(t)
	writeSquashBackup(t, squashBackupRoot(t, d), squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	calls := 0
	scriptSquashRun(d, &calls, doltsquash.RunResult{Summary: doltsquash.RunSummary{CommitsBefore: 900, AfterRead: true}}, nil)
	if _, err := updateMaintenanceGCState(d.config.TownRoot, squashTestNow, func(st *maintenanceGCState) {
		st.Squash["gt"] = squashRunRecord{LastRun: squashTestNow.Add(24 * time.Hour), Outcome: squashOutcomeCompleted}
	}); err != nil {
		t.Fatal(err)
	}

	d.runScheduledMaintenance()

	if calls != 0 {
		t.Errorf("the check started %d runs on a record dated a day ahead, want none", calls)
	}
	// A swallowed error runs nothing too: the check must say it did not decide.
	for _, want := range []string{"squash: WARNING: gt: doltsquash: the last run is in the future", "the check did not decide"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the check's log lacks %q: %q", want, logs.String())
		}
	}
}

// TestSquashRunItemTitleNamesTheSourceOnce: the escalation's title is the
// source, a colon and the message's first line, so a message that opens with
// the source again reads "squash: squash: gt: ..." (gt-i28gdi).
func TestSquashRunItemTitleNamesTheSourceOnce(t *testing.T) {
	t.Parallel()
	for _, e := range []squashLedgerEntry{
		{DB: "gt", Outcome: squashOutcomeFailed, Error: "the connection failed"},
		{DB: "gt", Outcome: squashOutcomeConflict, Conflict: "a table differs"},
	} {
		title := escalationTitle(squashAlertSource, squashRunItem(e, doltsquash.RunResult{}, "/ledger"))
		if !strings.HasPrefix(title, "squash: gt: the run ") || strings.Contains(title, "squash: squash:") {
			t.Errorf("the title for the %s outcome is %q, want one leading \"squash: gt: the run ...\"", e.Outcome, title)
		}
	}
}

// TestSquashCheckCleanCatalog pins gt-syec9g: a recovery that finds nothing (a
// nil Recovery and a nil error) costs reads only. The check goes on to the
// readings and Decide as before, and the recovery step writes no ledger line,
// raises no item and logs no line.
func TestSquashCheckCleanCatalog(t *testing.T) {
	t.Parallel()
	d, server, escalations, logs := squashTickDaemon(t, squashEnabled())
	root := squashBackupRoot(t, d)
	// A backup a night keeps, so the readings are readable and the check reaches Decide.
	writeSquashBackup(t, root, squashTestNow.Add(-6*time.Hour), squashTestNow.Add(-6*time.Hour+7*time.Second), 1<<20)
	var recovered []string
	d.maint.squashRecover = func(_ context.Context, _ *Daemon, db string, _ time.Time, _ *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
		recovered = append(recovered, db)
		return nil, nil
	}

	d.runScheduledMaintenance()

	if !slices.Equal(recovered, []string{"gt"}) {
		t.Errorf("the recovery ran for %v, want once for gt", recovered)
	}
	got := logs.String()
	// Decide's quiet-day reason is logged only after Decide has run.
	if !strings.Contains(got, "squash: gt: no threshold tripped") {
		t.Errorf("the check did not reach Decide after a clean recovery: %q", got)
	}
	if _, err := os.Stat(squashLedgerPath(d.config.TownRoot)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a clean recovery wrote the ledger: stat error %v, want the file absent", err)
	}
	if len(*escalations) != 0 {
		t.Errorf("a clean recovery raised an item: %v", *escalations)
	}
	for _, line := range strings.Split(got, "\n") {
		if strings.Contains(strings.ToLower(line), "recover") {
			t.Errorf("a clean recovery logged a line: %q", line)
		}
	}
	if squashDestructiveSent(server.queries) {
		t.Errorf("a clean recovery sent a statement that is not a read: %q", server.queries)
	}
}
