package daemon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/doltbackup"
	"github.com/steveyegge/gastown/internal/doltpause"
	"github.com/steveyegge/gastown/internal/doltserver"
)

// scheduled_maintenance's nightly backup (gt-8z769.5): once a day, when the
// backup duty is due, in the maintenance cycle and before the gc, every
// database is copied with
// CALL dolt_backup('sync-url', 'file://...') into
// ~/gt-backups/dolt/<date>/<db> (internal/doltbackup), and rotation keeps the
// newest fourteen. Restoring one is docs/dolt-restore.md.
//
// The copy goes through the running server, not the files under .dolt-data: a
// Dolt backup is the server's own consistent snapshot of a database's
// branches and working set (dolt_ignored tables included), so the server
// neither stops nor restarts, and nothing but the server ever opens the live
// data dir. A pause marker covers each database's copy.
//
// Order: backup first, then gc. The gc is the one maintenance step that has
// correlated with a Dolt panic, so it only runs once that night's backup is
// on disk; a failed backup escalates and skips the gc for the night. They
// never overlap: both run on the one maintenance goroutine.

const (
	// maintenanceBackupTimeout bounds one database's dolt_backup sync-url. A
	// full copy of the largest database (gt, ~0.5 GB) takes seconds; ten
	// minutes is a hang.
	maintenanceBackupTimeout = 10 * time.Minute

	// maintenanceBackupMethod is recorded in each night's manifest.
	maintenanceBackupMethod = "CALL dolt_backup('sync-url', 'file://<dir>/<db>') through the running server"
)

// maintenanceBackup takes tonight's backup unless it is already on disk. The
// outcome reads like a gc cycle's: deferred retries on the next tick, failed
// escalates and ends the night's maintenance. A completed result carries the
// databases tonight's backup holds — the manifest's list when the night was
// already on disk, else the databases copied — which is what the window's gc
// runs over (gcWindowBackedUp).
func (d *Daemon) maintenanceBackup(databases []string) maintenanceGCResult {
	s := d.maintenance()
	root, err := s.backupRoot()
	if err != nil {
		return d.maintenanceBackupFailed(fmt.Errorf("backup root: %w", err), "")
	}
	started := s.now()
	if held, taken := doltbackup.Held(root, started); taken {
		return maintenanceGCResult{outcome: gcOutcomeCompleted, backedUp: held}
	}

	// Someone else's deliberate outage (an operator) is not ours to
	// overwrite or end.
	if m := s.pauseCurrent(d.config.TownRoot, started); m != nil {
		d.logger.Printf("scheduled_maintenance: backup deferred: %s", m.Message())
		return maintenanceGCResult{outcome: gcOutcomeDeferred, reason: "backup: " + m.Message()}
	}
	// The copy takes doltMaintMu's read side, so it may run beside the daemon's
	// other Dolt tasks; the backup is the server's consistent snapshot, so that
	// overlap cannot tear it (docs/design/dolt-storage.md, History Compaction
	// Operations). Only a gc, which takes the write side, excludes it: the copy
	// must not run beside a dolt_gc (gt-3b4iou).
	if !d.doltMaintMu.TryRLock() {
		d.logger.Printf("scheduled_maintenance: backup deferred: a gc is in flight")
		return maintenanceGCResult{outcome: gcOutcomeDeferred, reason: "backup: a gc is in flight"}
	}
	defer d.doltMaintMu.RUnlock()

	partial := doltbackup.PartialDir(root, started)
	// A partial left by a daemon that died mid-backup is restarted from empty:
	// sync-url into a stale backup would mix two nights.
	if err := os.RemoveAll(partial); err != nil {
		return d.maintenanceBackupFailed(err, "")
	}
	if err := os.MkdirAll(partial, 0o755); err != nil {
		return d.maintenanceBackupFailed(err, "")
	}
	d.logger.Printf("scheduled_maintenance: backup of %d database(s) to %s", len(databases), partial)

	parent := d.ctx
	if parent == nil {
		parent = context.Background()
	}
	counts := make(map[string]doltbackup.CopyCounts)
	for _, db := range databases {
		dest := filepath.Join(partial, db)
		c, countErr, err := d.maintenanceBackupOne(parent, db, dest)
		if err == nil {
			err = backupVisible(root, dest)
		}
		if err != nil {
			if rmErr := os.RemoveAll(partial); rmErr != nil {
				d.logger.Printf("scheduled_maintenance: WARNING: cannot remove failed backup %s: %v", partial, rmErr)
			}
			// A canceled copy under shutdown is interrupted, not failed (as the gc's branch).
			if d.shuttingDown() && errors.Is(err, context.Canceled) {
				d.logger.Printf("scheduled_maintenance: backup of %s interrupted by daemon shutdown: %v - not a backup failure", db, err)
				return maintenanceGCResult{outcome: gcOutcomeInterrupted, reason: err.Error()}
			}
			// Another actor holds the marker: the night waits for the next tick.
			if errors.Is(err, doltpause.ErrHeld) {
				d.logger.Printf("scheduled_maintenance: backup deferred: %v", err)
				return maintenanceGCResult{outcome: gcOutcomeDeferred, reason: "backup: " + err.Error()}
			}
			return d.maintenanceBackupFailed(err, db)
		}
		if countErr != nil {
			d.logger.Printf("scheduled_maintenance: WARNING: backup row counts for %s: %v — copied without counts", db, countErr)
			s.escalate(d, "scheduled_maintenance", fmt.Sprintf(
				"scheduled_maintenance: nightly backup of %s recorded no row counts: %v\n"+
					"The database is copied with no counts entry, so a restore check cannot compare its rows.", db, countErr))
		} else {
			counts[db] = c
		}
	}

	final, err := doltbackup.Commit(root, doltbackup.Manifest{
		Started: started, Finished: s.now(), Databases: databases, Method: maintenanceBackupMethod, Counts: counts,
	})
	if err != nil {
		return d.maintenanceBackupFailed(fmt.Errorf("commit %s: %w", partial, err), "")
	}
	d.logger.Printf("scheduled_maintenance: backup complete: %s (%s) in %v",
		final, strings.Join(databases, ", "), s.now().Sub(started).Round(time.Millisecond))

	removed, err := doltbackup.Rotate(root, doltbackup.Keep)
	if len(removed) > 0 {
		d.logger.Printf("scheduled_maintenance: backup rotation removed %s (keeping %d)", strings.Join(removed, ", "), doltbackup.Keep)
	}
	if err != nil {
		// The night's backup is on disk; a rotation failure only costs space.
		d.logger.Printf("scheduled_maintenance: WARNING: backup rotation: %v", err)
	}
	return maintenanceGCResult{outcome: gcOutcomeCompleted, backedUp: databases}
}

// backupVisible confirms that the copy sync-url reported as written is in this
// daemon's own view of the backup root. The Dolt server writes to its own view
// of the path; when the root is not shared with it, the copy lands where this
// daemon cannot read it. The partial night is then not kept: its manifest would
// mark a night taken that this host cannot restore from.
func backupVisible(root, dest string) error {
	fi, err := os.Stat(dest)
	if err != nil {
		return fmt.Errorf("backup root %s is not shared with the Dolt server: sync-url wrote no %s in this daemon's view: %w", root, dest, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("backup root %s is not shared with the Dolt server: %s is not a directory in this daemon's view", root, dest)
	}
	return nil
}

// backupDatabases lists the databases a backup covers. external is the tick's
// one gcExternal answer: an external server's data dir is not this host's, so
// its list comes from the server; a local server's list is discovered in the
// data dir.
func (d *Daemon) backupDatabases(external bool) ([]string, error) {
	s := d.maintenance()
	if external {
		return s.serverDatabases(d)
	}
	return s.gcDatabases(d.maintenanceDataDir())
}

// externalDatabasesError is the failure an external server's database list ends
// a backup with: the list's own error, or a server that serves no database. It
// is nil when the list names at least one.
func externalDatabasesError(databases []string, err error) error {
	if err != nil {
		return fmt.Errorf("listing the databases the Dolt server serves: %w", err)
	}
	if len(databases) == 0 {
		return errors.New("the Dolt server serves no databases")
	}
	return nil
}

// maintenanceServerDatabases lists the databases the Dolt server serves through
// the lister the offsite backup uses (listServerJsonlDatabases), so the two read
// one server. The town's Dolt endpoint is read once for the list. A name that
// is not a valid database name never reaches a backup path, as in the data-dir
// discovery (discoverMaintenanceDatabases).
func (d *Daemon) maintenanceServerDatabases() ([]string, error) {
	workDir, err := doltserver.ClientWorkDir(&doltserver.Config{DataDir: d.maintenanceDataDir(), TownRoot: d.config.TownRoot})
	if err != nil {
		return nil, err
	}
	served, err := d.listServerJsonlDatabases(workDir, d.resolveJsonlTarget())
	if err != nil {
		return nil, err
	}
	var out []string
	for _, db := range served {
		if validMaintenanceDBName(db) == nil {
			out = append(out, db)
		}
	}
	return out, nil
}

// maintenanceBackupOne copies one database under its own pause marker, reading
// its row counts before and after the copy while the marker is held. The marker
// is removed whatever the outcome; one the daemon cannot remove lapses at its
// until. err is the copy's failure; a failed count is returned as countErr, so
// the copy stands and the caller reports it with no counts entry.
func (d *Daemon) maintenanceBackupOne(parent context.Context, db, dest string) (counts doltbackup.CopyCounts, countErr, err error) {
	s := d.maintenance()
	start := s.now()
	marker := doltpause.Marker{
		Actor:  maintenancePauseActor,
		Reason: fmt.Sprintf("nightly backup of %s", db),
		Since:  start,
		Until:  start.Add(maintenanceBackupTimeout + maintenancePauseSlack),
	}
	if err := s.pauseWrite(d.config.TownRoot, marker); err != nil {
		return counts, nil, fmt.Errorf("cannot write pause marker, backup not run: %w", err)
	}
	defer func() {
		if _, err := s.pauseRemove(d.config.TownRoot); err != nil {
			d.logger.Printf("scheduled_maintenance: WARNING: cannot remove pause marker: %v — it lapses at %s",
				err, marker.Until.Format(time.RFC3339))
		}
	}()

	count := func(markerUntil, copyDeadline time.Time) (doltbackup.RowCounts, error) {
		budget, err := backupCountBudget(s.now(), markerUntil, copyDeadline)
		if err != nil {
			return doltbackup.RowCounts{}, err
		}
		ctx, cancel := context.WithTimeout(parent, budget)
		defer cancel()
		return s.backupCounts(ctx, d, db)
	}
	// doltBackupCounts (maintenance_backup_counts.go) already bounds each read
	// by maintenanceBackupCountsTimeout; the caller adds the marker's until and
	// the copy's deadline. A count failure never fails the copy.
	before, beforeErr := count(marker.Until, time.Time{})
	ctx, cancel := context.WithTimeout(parent, maintenanceBackupTimeout)
	defer cancel()
	copyDeadline := s.now().Add(maintenanceBackupTimeout)
	if err := s.backupExec(ctx, d, db, dest); err != nil {
		return doltbackup.CopyCounts{}, nil, err
	}
	after, afterErr := count(marker.Until, copyDeadline)
	d.logger.Printf("scheduled_maintenance: backup %s: done in %v", db, s.now().Sub(start).Round(time.Millisecond))
	return doltbackup.CopyCounts{Before: before, After: after}, errors.Join(beforeErr, afterErr), nil
}

// backupCountBudget returns how long one row-count read may run: the smallest
// of maintenanceBackupCountsTimeout, marker.Until minus now and, after the
// copy, the copy's deadline minus now; a passed bound returns its error.
func backupCountBudget(now, markerUntil, copyDeadline time.Time) (time.Duration, error) {
	budget := min(maintenanceBackupCountsTimeout, markerUntil.Sub(now))
	if !copyDeadline.IsZero() {
		budget = min(budget, copyDeadline.Sub(now))
	}
	if budget > 0 {
		return budget, nil
	}
	if !now.Before(markerUntil) {
		return 0, fmt.Errorf("the pause marker's until %s has passed", markerUntil.Format(time.RFC3339))
	}
	return 0, fmt.Errorf("the copy's deadline %s has passed", copyDeadline.Format(time.RFC3339))
}

// maintenanceBackupFailed escalates a failed backup and ends the night's
// maintenance: the gc does not run without a fresh backup.
func (d *Daemon) maintenanceBackupFailed(err error, db string) maintenanceGCResult {
	what := "nightly backup"
	if db != "" {
		what = "nightly backup of " + db
	}
	d.logger.Printf("scheduled_maintenance: %s FAILED: %v — no gc tonight", what, err)
	d.maintenance().escalate(d, "scheduled_maintenance", fmt.Sprintf(
		"scheduled_maintenance: %s failed: %v\n"+
			"No backup was kept for tonight and the gc was skipped. The previous nights under ~/gt-backups/dolt "+
			"are untouched. Collect gt dolt status before any Dolt restart.", what, err))
	return maintenanceGCResult{outcome: gcOutcomeFailed, reason: err.Error()}
}

// doltBackupSyncURL runs CALL dolt_backup('sync-url', 'file://<dest>') for db
// through the running server, which writes the backup to dest.
func (d *Daemon) doltBackupSyncURL(ctx context.Context, db, dest string) error {
	if err := validMaintenanceDBName(db); err != nil {
		return err
	}
	if !filepath.IsAbs(dest) {
		return fmt.Errorf("backup destination %q is not absolute", dest)
	}
	// interpolateParams: the driver quotes the URL into the statement, so a
	// prepared CALL is never needed.
	conn, err := sql.Open("mysql", d.maintenanceDSN(db, maintenanceBackupTimeout)+"&interpolateParams=true")
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)

	if _, err := conn.ExecContext(ctx, "CALL dolt_backup('sync-url', ?)", "file://"+filepath.ToSlash(dest)); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("dolt_backup sync-url: timeout: %w", err)
		}
		return fmt.Errorf("dolt_backup sync-url: %w", err)
	}
	return nil
}
