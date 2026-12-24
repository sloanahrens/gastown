package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/doltbackup"
	"github.com/steveyegge/gastown/internal/doltpause"
)

// The nightly backup runs through the same fakes as the gc (withGCFakes):
// the copy, the clock, the pause marker and the escalation sink are seams,
// and the backup root is a t.TempDir(). TestIntegrationNightlyBackupRestores
// runs the real CALL dolt_backup against a server.

func TestScheduledMaintenanceBacksUpBeforeGCUnderPause(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.sizes = map[string]gcMeasure{"gt": {633 * mib, 0}, "hq": {631 * mib, 0}}
	d.patrolConfig = gcModeConfig()

	dueCycleTick(t, d)

	// Each copy and each gc sits between its own marker write and remove,
	// and every copy is done before the first gc.
	want := "write nightly backup of gt,backup gt,remove," +
		"write nightly backup of hq,backup hq,remove," +
		"write gt,gc gt,remove,write hq,gc hq,remove"
	if got := strings.Join(f.events, ","); got != want {
		t.Errorf("events = %s\nwant     %s", got, want)
	}
	if f.marker != nil {
		t.Errorf("pause marker left behind: %+v", f.marker)
	}
	for _, m := range f.written[:2] {
		if m.Actor != maintenancePauseActor || !m.Until.Equal(gcTestNow.Add(maintenanceBackupTimeout+maintenancePauseSlack)) {
			t.Errorf("backup marker = %+v, want actor %s until now+backup timeout+slack", m, maintenancePauseActor)
		}
	}

	b, ok, err := doltbackup.Newest(f.backupRoot)
	if err != nil || !ok {
		t.Fatalf("no backup committed: %v", err)
	}
	if b.Path != doltbackup.Dir(f.backupRoot, gcTestNow) || !b.Has("gt") || !b.Has("hq") {
		t.Errorf("backup = %+v, want tonight's with gt and hq", b)
	}
	for _, db := range []string{"gt", "hq"} {
		if _, err := os.Stat(filepath.Join(b.Path, db)); err != nil {
			t.Errorf("backup has no %s directory: %v", db, err)
		}
	}
	if len(f.escalations) != 0 {
		t.Errorf("successful run escalated: %v", f.escalations)
	}
}

// A gc deferred by a busy town retries on the next tick; the backup it
// already took is not taken again.
func TestScheduledMaintenanceGCRetryDoesNotRepeatBackup(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.sizes = map[string]gcMeasure{"hq": {631 * mib, 0}}
	f.quietUntil = 0 // busy
	d.patrolConfig = gcModeConfig()

	dueCycleTick(t, d)
	if strings.Join(f.backupCalls, ",") != "hq" || len(f.gcCalls) != 0 {
		t.Fatalf("busy tick: backups %v, gc %v; want the backup and no gc", f.backupCalls, f.gcCalls)
	}

	f.quietUntil = -1
	dueCycleTick(t, d)
	if len(f.backupCalls) != 1 {
		t.Errorf("retry tick backed up again: %v", f.backupCalls)
	}
	if strings.Join(f.gcCalls, ",") != "hq" {
		t.Errorf("retry tick gc = %v, want hq", f.gcCalls)
	}
}

// A failed copy leaves no partial night, removes the marker, escalates once,
// and skips the gc. The server is never stopped: the backup has no
// server-lifecycle call at all.
func TestScheduledMaintenanceBackupFailureSkipsGCAndUnpauses(t *testing.T) {
	t.Parallel()
	d, logs := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.sizes = map[string]gcMeasure{"gt": {633 * mib, 0}, "hq": {631 * mib, 0}}
	f.backupErr["hq"] = errors.New("dolt_backup sync-url: disk full")
	d.patrolConfig = gcModeConfig()

	dueCycleTick(t, d)

	if len(f.gcCalls) != 0 {
		t.Errorf("gc ran after a failed backup: %v", f.gcCalls)
	}
	if strings.Join(f.backupCalls, ",") != "gt,hq" {
		t.Errorf("backup calls = %v, want gt,hq once", f.backupCalls)
	}
	if f.marker != nil {
		t.Errorf("pause marker left behind after a failed backup: %+v", f.marker)
	}
	if len(f.escalations) != 1 || !strings.Contains(f.escalations[0], "nightly backup of hq failed: dolt_backup sync-url: disk full") {
		t.Errorf("escalations = %v, want one naming hq", f.escalations)
	}
	entries, err := os.ReadDir(f.backupRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("failed night left %d entr(ies) under the backup root, want none", len(entries))
	}
	if !strings.Contains(logs.String(), "no gc tonight") {
		t.Errorf("log does not say the gc was skipped:\n%s", logs.String())
	}
}

// TestScheduledMaintenanceBackupShutdownInterruptsNotFails: a copy canceled by a
// daemon shutdown ends the cycle interrupted, with no escalation, as the gc does.
// A cancel while live, or another error, still fails and escalates once.
func TestScheduledMaintenanceBackupShutdownInterruptsNotFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, cycle, wantLog string
		copyErr              error
		shuttingDown         bool
		escalations          int
	}{
		{"canceled while shutting down", "interrupted", "backup of hq interrupted by daemon shutdown", context.Canceled, true, 0},
		{"canceled while live", "failed", "nightly backup of hq FAILED", context.Canceled, false, 1},
		{"other error while shutting down", "failed", "nightly backup of hq FAILED", errors.New("dolt_backup sync-url: disk full"), true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, logs := gcTestDaemon(t)
			f := withGCFakes(t, d)
			f.sizes = map[string]gcMeasure{"hq": {631 * mib, 0}}
			f.backupErr["hq"] = tc.copyErr
			d.patrolConfig = gcModeConfig()
			d.ctx, d.cancel = context.WithCancel(context.Background())
			defer d.cancel()
			copyOne := d.maint.backupExec
			d.maint.backupExec = func(c context.Context, owner *Daemon, db, dest string) error {
				if tc.shuttingDown {
					d.cancel()
				}
				return copyOne(c, owner, db, dest)
			}
			dueCycleTick(t, d)
			if len(f.gcCalls) != 0 || f.marker != nil || len(f.escalations) != tc.escalations {
				t.Errorf("gc %v, marker %+v, escalations %v: want no gc, no marker, %d escalation(s)", f.gcCalls, f.marker, f.escalations, tc.escalations)
			}
			if entries, err := os.ReadDir(f.backupRoot); err != nil || len(entries) != 0 {
				t.Errorf("night left %d entr(ies) under the backup root (err %v), want none", len(entries), err)
			}
			if !strings.Contains(logs.String(), tc.wantLog) || !strings.Contains(logs.String(), "cycle "+tc.cycle) {
				t.Errorf("want the cycle %s and log %q:\n%s", tc.cycle, tc.wantLog, logs.String())
			}
		})
	}
}

// TestScheduledMaintenanceRequestLogsFailedBackup: a due cycle whose night
// fails before any database is copied logs the "nightly backup FAILED" alert
// and runs no gc. This is the log assertion the deleted window-start row
// carried, now driven through dueCycleTick (gt-usb54k).
func TestScheduledMaintenanceRequestLogsFailedBackup(t *testing.T) {
	t.Parallel()
	d, logs := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.sizes = map[string]gcMeasure{"hq": {631 * mib, 0}}
	d.patrolConfig = gcModeConfig()
	d.maint.backupRoot = func() (string, error) { return "", errors.New("backup root unavailable") }

	dueCycleTick(t, d)

	if len(f.gcCalls) != 0 {
		t.Errorf("gc ran after a failed backup: %v", f.gcCalls)
	}
	if !strings.Contains(logs.String(), "nightly backup FAILED") {
		t.Errorf("failed backup not logged:\n%s", logs.String())
	}
}

func TestMaintenanceBackupRotationKeepsFourteen(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	for daysAgo := 15; daysAgo >= 1; daysAgo-- {
		started := gcTestNow.AddDate(0, 0, -daysAgo)
		if err := os.MkdirAll(doltbackup.PartialDir(f.backupRoot, started), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := doltbackup.Commit(f.backupRoot, doltbackup.Manifest{Started: started, Databases: []string{"hq"}}); err != nil {
			t.Fatal(err)
		}
	}

	if res := d.maintenanceBackup([]string{"hq"}); res.outcome != gcOutcomeCompleted {
		t.Fatalf("outcome = %v (%s), want completed", res.outcome, res.reason)
	}

	all, err := doltbackup.List(f.backupRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 14 {
		t.Fatalf("%d backups after rotation, want 14", len(all))
	}
	if first, last := filepath.Base(all[0].Path), filepath.Base(all[len(all)-1].Path); first != "2026-09-18" || last != "2026-10-01" {
		t.Errorf("kept %s..%s, want 2026-09-18..2026-10-01", first, last)
	}
}

func TestMaintenanceBackupTakenOncePerNight(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)

	d.maintenanceBackup([]string{"hq"})
	if res := d.maintenanceBackup([]string{"hq"}); res.outcome != gcOutcomeCompleted {
		t.Errorf("second call outcome = %v, want completed", res.outcome)
	}
	if len(f.backupCalls) != 1 {
		t.Errorf("backup calls = %v, want one per night", f.backupCalls)
	}

	// The next night takes a new one.
	d.maint.now = func() time.Time { return gcTestNow.Add(24 * time.Hour) }
	d.maintenanceBackup([]string{"hq"})
	if len(f.backupCalls) != 2 {
		t.Errorf("next night's backup not taken: %v", f.backupCalls)
	}
}

// A night already on disk reports the databases its manifest holds, not the
// tick's list: the window's gc runs over the manifest's set alone (gt-gd75is).
func TestMaintenanceBackupReportsTheNightOnDisk(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	writeWindowNightBackup(t, f.backupRoot, gcTestNow, "hq")

	res := d.maintenanceBackup([]string{"hq", "newdb"})

	if res.outcome != gcOutcomeCompleted {
		t.Fatalf("outcome = %v (%s), want completed", res.outcome, res.reason)
	}
	if got := strings.Join(res.backedUp, ","); got != "hq" {
		t.Errorf("backedUp = %s, want hq — the manifest's list, not the tick's", got)
	}
	if len(f.backupCalls) != 0 {
		t.Errorf("backup calls = %v, want none for a night already on disk", f.backupCalls)
	}
}

func TestMaintenanceBackupRestartsAStalePartial(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	stale := filepath.Join(doltbackup.PartialDir(f.backupRoot, gcTestNow), "gone-db")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}

	if res := d.maintenanceBackup([]string{"hq"}); res.outcome != gcOutcomeCompleted {
		t.Fatalf("outcome = %v (%s)", res.outcome, res.reason)
	}
	if _, err := os.Stat(filepath.Join(doltbackup.Dir(f.backupRoot, gcTestNow), "gone-db")); !os.IsNotExist(err) {
		t.Errorf("tonight's backup kept a crashed attempt's directory: %v", err)
	}
}

func TestMaintenanceBackupDefersToAnotherActorsPause(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.foreignPause = &doltpause.Marker{Actor: "operator", Reason: "manual restore", Until: gcTestNow.Add(time.Hour)}

	res := d.maintenanceBackup([]string{"hq"})
	if res.outcome != gcOutcomeDeferred || !strings.Contains(res.reason, "manual restore") {
		t.Errorf("outcome = %v (%s), want deferred naming the pause", res.outcome, res.reason)
	}
	if len(f.backupCalls) != 0 || len(f.written) != 0 {
		t.Errorf("backup ran or overwrote another actor's marker: calls %v, written %v", f.backupCalls, f.written)
	}
}

// The marker write for hq finds another actor's marker (the error Claim
// returns, wrapping doltpause.ErrHeld) after gt is copied. The night's partial
// is removed, the backup defers to the next tick, and nothing escalates
// (gt-dty8q3).
func TestMaintenanceBackupDefersWhenTheMarkerIsClaimed(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.sizes = map[string]gcMeasure{"gt": {633 * mib, 0}, "hq": {631 * mib, 0}}
	write := d.maint.pauseWrite
	d.maint.pauseWrite = func(root string, m doltpause.Marker) error {
		if m.Reason == "nightly backup of hq" {
			held := doltpause.Marker{Actor: "operator", Reason: "manual restore", Until: gcTestNow.Add(time.Hour)}
			return &doltpause.Error{Marker: held, Cause: doltpause.ErrHeld}
		}
		return write(root, m)
	}

	res := d.maintenanceBackup([]string{"gt", "hq"})
	if res.outcome != gcOutcomeDeferred || !strings.Contains(res.reason, "operator") {
		t.Errorf("outcome = %v (%s), want deferred naming the holder", res.outcome, res.reason)
	}
	if strings.Join(f.backupCalls, ",") != "gt" {
		t.Errorf("backup calls = %v, want gt only", f.backupCalls)
	}
	entries, err := os.ReadDir(f.backupRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("deferred night left %d entr(ies) under the backup root, want none", len(entries))
	}
	if f.marker != nil {
		t.Errorf("pause marker left behind: %+v", f.marker)
	}
	if len(f.escalations) != 0 {
		t.Errorf("deferred backup escalated: %v", f.escalations)
	}
}

// The backup is a read through the running server, so it holds the read side of
// doltMaintMu like the daemon's other Dolt tasks and waits for none of them;
// only a gc, which takes the write side, defers it (gt-3b4iou).
func TestMaintenanceBackupRunsBesideADaemonDoltTask(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	release, ok := d.tryDoltTask("wisp_reaper")
	if !ok {
		t.Fatal("could not take the read side")
	}
	defer release()

	if res := d.maintenanceBackup([]string{"hq"}); res.outcome != gcOutcomeCompleted {
		t.Errorf("outcome = %v (%s), want completed", res.outcome, res.reason)
	}
	if len(f.backupCalls) != 1 {
		t.Errorf("backup calls = %v, want hq: a read-side task deferred the backup", f.backupCalls)
	}
}

// A gc holds the write side while it runs dolt_gc, so the backup waits for it
// and retries on the next tick (gt-3b4iou).
func TestMaintenanceBackupDefersWhileAGCHoldsTheWriteSide(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	d.doltMaintMu.Lock() // a gc in flight
	defer d.doltMaintMu.Unlock()

	res := d.maintenanceBackup([]string{"hq"})
	if res.outcome != gcOutcomeDeferred || !strings.Contains(res.reason, "a gc is in flight") {
		t.Errorf("outcome = %v (%s), want deferred naming the gc", res.outcome, res.reason)
	}
	if len(f.backupCalls) != 0 {
		t.Errorf("backup ran while a gc held the write side: %v", f.backupCalls)
	}
}

func TestMaintenanceBackupRefusesWhenPauseCannotBeWritten(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.writeErr = errors.New("read-only daemon dir")

	if res := d.maintenanceBackup([]string{"hq"}); res.outcome != gcOutcomeFailed {
		t.Errorf("outcome = %v, want failed", res.outcome)
	}
	if len(f.backupCalls) != 0 {
		t.Errorf("backup ran without a pause marker: %v", f.backupCalls)
	}
}

// The default pause seams keep another actor's marker (gt-wjj198). Until is
// relative to time.Now because the defaults read the real clock.
func TestMaintenancePauseDefaultsKeepAnotherActorsMarker(t *testing.T) {
	t.Parallel()
	until := time.Now().Add(doltpause.MaxDuration)

	d, _ := gcTestDaemon(t)
	root := d.config.TownRoot
	s := d.maintenance()
	if err := doltpause.Write(root, doltpause.Marker{Actor: "operator", Reason: "manual restore", Until: until}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(doltpause.Path(root))
	if err != nil {
		t.Fatal(err)
	}
	err = s.pauseWrite(root, doltpause.Marker{Actor: maintenancePauseActor, Reason: "nightly backup of hq", Until: until})
	if !errors.Is(err, doltpause.ErrHeld) {
		t.Errorf("pauseWrite over another actor's marker = %v, want ErrHeld", err)
	}
	if removed, err := s.pauseRemove(root); removed || err != nil {
		t.Errorf("pauseRemove over another actor's marker = %v, %v, want false, nil", removed, err)
	}
	if after, err := os.ReadFile(doltpause.Path(root)); err != nil || string(after) != string(before) {
		t.Errorf("another actor's marker changed to %q (err %v), want %q", after, err, before)
	}

	if err := doltpause.Write(root, doltpause.Marker{Actor: maintenancePauseActor, Reason: "nightly backup of hq", Until: until}); err != nil {
		t.Fatal(err)
	}
	if removed, err := s.pauseRemove(root); !removed || err != nil {
		t.Errorf("pauseRemove over own marker = %v, %v, want true, nil", removed, err)
	}
	if _, err := os.Stat(doltpause.Path(root)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("own marker left behind: %v", err)
	}
}

func TestDoltBackupSyncURLRefusesBadInputBeforeConnecting(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	for _, db := range []string{"", "../hq", "hq?allowAllFiles=true", ".dolt", "a b"} {
		if err := d.doltBackupSyncURL(context.Background(), db, "/abs"); err == nil || !strings.Contains(err.Error(), "invalid database name") {
			t.Errorf("doltBackupSyncURL(%q) = %v, want invalid-name error", db, err)
		}
	}
	if err := d.doltBackupSyncURL(context.Background(), "hq", "relative/dir"); err == nil || !strings.Contains(err.Error(), "not absolute") {
		t.Errorf("relative destination = %v, want refusal", err)
	}
}

// sync-url that reports success but writes nothing this daemon can see: the
// Dolt server's backup root is not the one the daemon reads.
func TestMaintenanceBackupRefusesAnUnsharedRoot(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	d.maint.backupExec = func(_ context.Context, _ *Daemon, db, _ string) error {
		f.backupCalls = append(f.backupCalls, db)
		return nil
	}

	res := d.maintenanceBackup([]string{"gt"})

	if res.outcome != gcOutcomeFailed || !strings.Contains(res.reason, f.backupRoot) || !strings.Contains(res.reason, "not shared with the Dolt server") {
		t.Errorf("outcome = %v (%s), want failed naming %s and the unshared root", res.outcome, res.reason, f.backupRoot)
	}
	if len(f.escalations) != 1 || !strings.Contains(f.escalations[0], "not shared with the Dolt server") {
		t.Errorf("escalations = %v, want one naming the unshared root", f.escalations)
	}
	if b, ok, err := doltbackup.Newest(f.backupRoot); err != nil || ok {
		t.Errorf("a night was kept for an unshared root: %+v (ok %v, err %v)", b, ok, err)
	}
	if doltbackup.Taken(f.backupRoot, gcTestNow) {
		t.Error("tonight is marked taken although its copy is not visible")
	}
	entries, err := os.ReadDir(f.backupRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("failed night left %d entr(ies) under the backup root, want none", len(entries))
	}
}

// backupVisible is a directory check in this daemon's own view of the root: the
// copy is visible when a directory sits at its path. A missing copy, or a plain
// file where the copy belongs, is refused and names the root.
func TestMaintenanceBackupVisibleNeedsADirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	partial := filepath.Join(root, "2026-10-01.partial")
	visible := filepath.Join(partial, "gt")
	if err := os.MkdirAll(visible, 0o755); err != nil {
		t.Fatal(err)
	}
	asFile := filepath.Join(partial, "hq")
	if err := os.WriteFile(asFile, []byte("not a copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(partial, "missing")

	if err := backupVisible(root, visible); err != nil {
		t.Errorf("visible copy refused: %v", err)
	}
	for _, dest := range []string{missing, asFile} {
		err := backupVisible(root, dest)
		if err == nil || !strings.Contains(err.Error(), root) || !strings.Contains(err.Error(), "not shared with the Dolt server") {
			t.Errorf("backupVisible(%s) = %v, want a refusal naming the root %s", dest, err, root)
		}
	}
}

// The databases of an external server come from the server; a local server's
// come from its data dir. The backup root is the same either way.
func TestMaintenanceBackupDatabasesFollowsTheServer(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name            string
		external        bool
		wantDBs         string
		wantServerCalls int
	}{
		{name: "local server lists the data dir", external: false, wantDBs: "hq", wantServerCalls: 0},
		{name: "external server lists through the server", external: true, wantDBs: "gt", wantServerCalls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := gcTestDaemon(t)
			f := withGCFakes(t, d)
			f.sizes = map[string]gcMeasure{"hq": {1 * mib, 0}}
			f.serverDBs = []string{"gt"}

			got, err := d.backupDatabases(tc.external)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(got, ",") != tc.wantDBs || f.serverCalls != tc.wantServerCalls {
				t.Errorf("databases = %v (server listed %d times), want %s (server listed %d times)",
					got, f.serverCalls, tc.wantDBs, tc.wantServerCalls)
			}
		})
	}
}

// The default lister is the offsite backup's (listServerJsonlDatabases): SHOW
// DATABASES through its export runner, with system databases and invalid names
// dropped.
func TestMaintenanceServerDatabasesUsesTheSharedLister(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	d.jsonlTargetFn = func() jsonlTarget {
		return jsonlTarget{useServer: true, host: "127.0.0.1", port: 3307, user: "root"}
	}
	var tables []string
	d.jsonlExportRunFn = func(_ context.Context, _ *exec.Cmd, table string, _ time.Duration) ([]byte, error) {
		tables = append(tables, table)
		return []byte(`{"rows":[{"Database":"gt"},{"Database":"information_schema"},{"Database":"../etc"},{"Database":"hq"}]}`), nil
	}

	got, err := d.maintenanceServerDatabases()

	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "gt,hq" {
		t.Errorf("databases = %v, want gt,hq", got)
	}
	if strings.Join(tables, ",") != "SHOW DATABASES" {
		t.Errorf("lister ran %v, want one SHOW DATABASES", tables)
	}
}

// A failed SHOW DATABASES is the list's error, never an empty list that would
// read as a backup of nothing.
func TestMaintenanceServerDatabasesReturnsTheListerError(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	d.jsonlTargetFn = func() jsonlTarget {
		return jsonlTarget{useServer: true, host: "127.0.0.1", port: 3307, user: "root"}
	}
	d.jsonlExportRunFn = func(context.Context, *exec.Cmd, string, time.Duration) ([]byte, error) {
		return nil, errors.New("dolt sql: connection refused")
	}

	got, err := d.maintenanceServerDatabases()

	if err == nil || !strings.Contains(err.Error(), "connection refused") || got != nil {
		t.Errorf("databases = %v, err = %v; want no list and the lister's error", got, err)
	}
}

// A town root that is a file cannot hold the Dolt client directory, so the
// list is refused rather than run from a directory that does not exist.
func TestMaintenanceServerDatabasesRefusesAnUnusableClientDir(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	townFile := filepath.Join(t.TempDir(), "town")
	if err := os.WriteFile(townFile, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.config.TownRoot = townFile
	d.jsonlTargetFn = func() jsonlTarget {
		t.Error("the Dolt endpoint was read for a list that cannot run")
		return jsonlTarget{}
	}

	if got, err := d.maintenanceServerDatabases(); err == nil || got != nil {
		t.Errorf("databases = %v, err = %v; want the client directory error", got, err)
	}
}

// A scheduled tick with an external server takes the night's backup from the
// server's list and then runs the gc over SQL: the server's data dir is not on
// this host, so nothing is measured, due is the week alone, and both databases
// (never gc'd) tie for the order, which goes by name (gt-lc16x3).
func TestScheduledMaintenanceExternalServerTakesBackupThenGC(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.serverDBs = []string{"gt", "hq"} // the local data dir holds nothing
	d.maint.gcExternal = func(*Daemon) (bool, string) { return true, "Dolt server is externally managed" }
	d.patrolConfig = gcModeConfig()

	dueCycleTick(t, d)

	if strings.Join(f.backupCalls, ",") != "gt,hq" {
		t.Errorf("backup calls = %v, want gt,hq from the server", f.backupCalls)
	}
	if strings.Join(f.gcCalls, ",") != "gt,hq" {
		t.Errorf("gc calls = %v, want gt,hq over SQL in name order", f.gcCalls)
	}
	if got := d.scheduledMaintenanceRun.last(); !got.Equal(gcTestNow) {
		t.Errorf("recorded last run = %v, want the cycle's completion time %v", got, gcTestNow)
	}
}

// A tick takes one gcExternal answer for its own branches and then starts the
// cycle the reconciler would start, whose own list asks once more: the tick
// asks in runScheduledMaintenance and the start asks in reconcilerCycleList.
// The cycle's backup comes from the server's list, and a later tick with no
// request probes once.
func TestScheduledMaintenanceProbesExternalServerOncePerTick(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.serverDBs = []string{"hq"}
	probes := 0
	d.maint.gcExternal = func(*Daemon) (bool, string) {
		probes++
		return true, "Dolt server is externally managed"
	}
	d.patrolConfig = gcModeConfig()

	dueCycleTick(t, d)
	if probes != 2 {
		t.Errorf("the tick and the start each probe once: gcExternal probed %d times, want 2", probes)
	}
	if strings.Join(f.backupCalls, ",") != "hq" {
		t.Errorf("in-window backup calls = %v, want hq", f.backupCalls)
	}

	probes = 0
	d.maint.now = func() time.Time { return gcTestNow.Add(5 * time.Hour) }
	d.runScheduledMaintenance()
	if probes != 1 {
		t.Errorf("out-of-window tick probed gcExternal %d times, want 1", probes)
	}
}

// The keep-fourteen prune runs over the external server's backup root as it
// does for a local one: tonight's night is taken and the oldest is removed.
func TestScheduledMaintenanceExternalServerKeepsNewestFourteen(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.serverDBs = []string{"hq"}
	for daysAgo := 14; daysAgo >= 1; daysAgo-- {
		started := gcTestNow.AddDate(0, 0, -daysAgo)
		if err := os.MkdirAll(doltbackup.PartialDir(f.backupRoot, started), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := doltbackup.Commit(f.backupRoot, doltbackup.Manifest{Started: started, Databases: []string{"hq"}}); err != nil {
			t.Fatal(err)
		}
	}
	d.maint.gcExternal = func(*Daemon) (bool, string) { return true, "Dolt server is externally managed" }
	d.patrolConfig = gcModeConfig()

	dueCycleTick(t, d)

	all, err := doltbackup.List(f.backupRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != doltbackup.Keep {
		t.Fatalf("%d backups after rotation, want %d", len(all), doltbackup.Keep)
	}
	if last := filepath.Base(all[len(all)-1].Path); last != "2026-10-01" {
		t.Errorf("newest kept = %s, want tonight 2026-10-01", last)
	}
	if first := filepath.Base(all[0].Path); first != "2026-09-18" {
		t.Errorf("oldest kept = %s, want 2026-09-18 (the 14th night back is removed)", first)
	}
}

// A committed night's backup.json holds each database's counts read just before
// and just after its copy, under its pause marker.
func TestScheduledMaintenanceBackupRecordsRowCounts(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.sizes = map[string]gcMeasure{"gt": {}, "hq": {}}
	d.patrolConfig = gcModeConfig()
	next := map[string]int64{"gt": 10, "hq": 100}
	d.maint.backupCounts = func(_ context.Context, _ *Daemon, db string) (doltbackup.RowCounts, error) {
		f.events = append(f.events, "count "+db)
		n := next[db]
		next[db] += 5
		return doltbackup.RowCounts{Issues: n, Events: n * 2}, nil
	}
	dueCycleTick(t, d)
	wantEvents := "write nightly backup of gt,count gt,backup gt,count gt,remove," +
		"write nightly backup of hq,count hq,backup hq,count hq,remove"
	if got := strings.Join(f.events, ","); !strings.HasPrefix(got, wantEvents) {
		t.Errorf("events = %s, want prefix %s", got, wantEvents)
	}
	b, ok, err := doltbackup.Newest(f.backupRoot)
	if err != nil || !ok {
		t.Fatalf("no backup committed: %v", err)
	}
	want := map[string]doltbackup.CopyCounts{
		"gt": {Before: doltbackup.RowCounts{Issues: 10, Events: 20}, After: doltbackup.RowCounts{Issues: 15, Events: 30}},
		"hq": {Before: doltbackup.RowCounts{Issues: 100, Events: 200}, After: doltbackup.RowCounts{Issues: 105, Events: 210}},
	}
	for db, w := range want {
		if got := b.Manifest.Counts[db]; got != w {
			t.Errorf("counts[%s] = %+v, want %+v", db, got, w)
		}
	}
}

// A failed count never fails or drops the night: the database keeps its copy,
// gets no Counts entry, logs a WARNING and raises one escalation naming it.
func TestScheduledMaintenanceBackupCountFailureKeepsNight(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		failBefore, failAfter bool
	}{{"before fails", true, false}, {"after fails", false, true}, {"both fail", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, logs := gcTestDaemon(t)
			f := withGCFakes(t, d)
			calls := map[string]int{}
			d.maint.backupCounts = func(_ context.Context, _ *Daemon, db string) (doltbackup.RowCounts, error) {
				calls[db]++
				if db == "hq" && ((calls[db] == 1 && tc.failBefore) || (calls[db] == 2 && tc.failAfter)) {
					return doltbackup.RowCounts{}, errors.New("row-count read failed")
				}
				return doltbackup.RowCounts{Issues: 10, Events: 20}, nil
			}
			if res := d.maintenanceBackup([]string{"gt", "hq"}); res.outcome != gcOutcomeCompleted {
				t.Fatalf("outcome = %v (%s), want completed", res.outcome, res.reason)
			}
			b, ok, err := doltbackup.Newest(f.backupRoot)
			if err != nil || !ok || !b.Has("gt") || !b.Has("hq") {
				t.Fatalf("night not committed with gt and hq: %+v (ok %v, err %v)", b, ok, err)
			}
			if c := b.Manifest.Counts; len(c) != 1 || c["gt"].Before.Issues != 10 || c["gt"].After.Events != 20 {
				t.Errorf("counts = %+v, want gt's pair only", c)
			}
			if len(f.escalations) != 1 || !strings.Contains(f.escalations[0], "backup of hq") {
				t.Errorf("escalations = %v, want one naming hq", f.escalations)
			}
			log := logs.String()
			if i := strings.Index(log, "WARNING: backup row counts"); i < 0 {
				t.Errorf("log lacks a row-count WARNING:\n%s", log)
			} else if line, _, _ := strings.Cut(log[i:], "\n"); !strings.Contains(line, "row counts for hq") || strings.Count(line, "hq") != 1 {
				t.Errorf("row-count WARNING must name hq once, got %q", line)
			}
		})
	}
}

// Row-count reads are bounded by the count timeout, the marker's until and the copy's deadline.
func TestScheduledMaintenanceBackupBoundsRowCounts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		advance time.Duration
		calls   int
		want    string
	}{
		{name: "within bounds", calls: 2},
		{name: "past copy deadline", advance: maintenanceBackupTimeout + time.Second, calls: 1, want: "copy's deadline"},
		{name: "past marker until", advance: maintenanceBackupTimeout + maintenancePauseSlack + time.Second, calls: 1, want: "pause marker's until"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, logs := gcTestDaemon(t)
			f := withGCFakes(t, d)
			now := gcTestNow
			d.maint.now = func() time.Time { return now }
			var calls []string
			d.maint.backupCounts = func(ctx context.Context, _ *Daemon, db string) (doltbackup.RowCounts, error) {
				if dl, ok := ctx.Deadline(); !ok || time.Until(dl) <= 0 || time.Until(dl) > maintenanceBackupCountsTimeout {
					t.Errorf("row-count read of %s deadline = %v (set %v), want at most %v away", db, dl, ok, maintenanceBackupCountsTimeout)
				}
				calls = append(calls, db)
				return doltbackup.RowCounts{Issues: 10, Events: 20}, nil
			}
			d.maint.backupExec = func(_ context.Context, _ *Daemon, db, dest string) error {
				now = now.Add(tc.advance)
				return os.MkdirAll(dest, 0o755)
			}
			if res := d.maintenanceBackup([]string{"gt"}); res.outcome != gcOutcomeCompleted {
				t.Fatalf("outcome = %v (%s), want completed", res.outcome, res.reason)
			}
			if len(calls) != tc.calls {
				t.Errorf("row-count reads = %v, want %d", calls, tc.calls)
			}
			b, ok, err := doltbackup.Newest(f.backupRoot)
			if err != nil || !ok || !b.Has("gt") {
				t.Fatalf("night not committed with gt: %+v (ok %v, err %v)", b, ok, err)
			}
			if tc.want == "" {
				if c, ok := b.Manifest.Counts["gt"]; !ok || c.Before.Issues != 10 || c.After.Events != 20 {
					t.Errorf("counts[gt] = %+v (ok %v), want the before/after pair", c, ok)
				}
				if len(f.escalations) != 0 {
					t.Errorf("escalations = %v, want none", f.escalations)
				}
				return
			}
			if _, ok := b.Manifest.Counts["gt"]; ok {
				t.Errorf("counts = %+v, want no entry for gt", b.Manifest.Counts)
			}
			if len(f.escalations) != 1 || !strings.Contains(f.escalations[0], "backup of gt") {
				t.Errorf("escalations = %v, want one naming gt", f.escalations)
			}
			if log := logs.String(); !strings.Contains(log, tc.want) {
				t.Errorf("log does not say the bound that passed (%s):\n%s", tc.want, log)
			}
		})
	}
}
