package daemon

import (
	"context"
	"database/sql"
	"os"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doltbackup"
	"github.com/steveyegge/gastown/internal/doltpause"
	"github.com/steveyegge/gastown/internal/doltsquash"
)

// maintenanceSeams are scheduled maintenance's side effects and host reads,
// replaceable in tests through Daemon.maint. Each nil field is the production
// behavior (see maintenance): a test sets only the ones it drives, on its own
// Daemon, so tests of different daemons never share one.
type maintenanceSeams struct {
	// now is the clock the gc triggers and the pause marker read.
	now func() time.Time
	// sleep pauses the gc's wait for doltMaintMu between attempts. A test
	// supplies a fake that advances the fake now it set, so the wait's bound
	// runs without real time passing.
	sleep func(time.Duration)
	// escalate raises maintenance findings as an escalation bead.
	escalate func(d *Daemon, source, message string)
	// pauseCurrent, pauseWrite and pauseRemove read, write and remove the
	// Dolt pause marker (internal/doltpause) around each gc call.
	pauseCurrent func(townRoot string, now time.Time) *doltpause.Marker
	pauseWrite   func(townRoot string, m doltpause.Marker) error
	pauseRemove  func(townRoot string) (bool, error)
	// gcDatabases discovers the databases under a data dir.
	gcDatabases func(dataDir string) ([]string, error)
	// gcExternal reports whether the Dolt server is not one this daemon can
	// measure on local disk.
	gcExternal func(d *Daemon) (bool, string)
	// serverDatabases lists the databases an external server serves (SHOW
	// DATABASES). The data dir is not this host's then, so gcDatabases cannot
	// list them.
	serverDatabases func(d *Daemon) ([]string, error)
	// mountInfo reads the process's mount table, which gcExternal parses to
	// prove the town root is the container's bind mount. A test supplies its
	// own table.
	mountInfo func() (string, error)
	// mountInfoPath is where the default mountInfo reads from; empty is
	// procSelfMountinfo. A test points it at a file it controls.
	mountInfoPath string
	// measure reads a database's on-disk size and old-gen size.
	measure func(dataDir, db string) (gcMeasure, error)
	// gcExec runs doltGCFull on one database.
	gcExec func(ctx context.Context, d *Daemon, db string) error
	// gcOpenDB opens the pool one gc call runs on. A test injects a fake
	// driver to observe the statement doltGCFull executes, without a server.
	gcOpenDB func(dsn string) (*sql.DB, error)
	// backupRoot is where the nightly backups live (~/gt-backups/dolt).
	backupRoot func() (string, error)
	// backupExec copies one database into the backup directory dest.
	backupExec func(ctx context.Context, d *Daemon, db, dest string) error
	// backupCounts reads one database's issue and event row counts.
	backupCounts func(ctx context.Context, d *Daemon, db string) (doltbackup.RowCounts, error)
	// countsOpenDB opens the pool a backup row-count read runs on.
	countsOpenDB func(dsn string) (*sql.DB, error)
	// archiveRead reads a database's dolt_log rows whose hashes no archive file
	// holds, oldest first (a read-only SELECT).
	archiveRead func(ctx context.Context, d *Daemon, db string, archived map[string]struct{}) ([]archiveCommit, error)
	// archiveEventsRead reads a database's events rows at or after the lookback
	// window's start, oldest first (a read-only SELECT).
	archiveEventsRead func(ctx context.Context, d *Daemon, db, since string) (archiveEvents, error)
	// archiveOpenDB opens the pool an archive read runs on. A test injects a
	// fake driver so a read's failure paths are reachable without a server.
	archiveOpenDB func(dsn string) (*sql.DB, error)
	// squashOpenDB opens the pool the daily squash check's reads run on. A
	// test injects a fake driver so the check's readings, and a read that
	// fails, are reachable without a server.
	squashOpenDB func(dsn string) (*sql.DB, error)
	// squashRun runs one due database's squash. A test scripts it so the
	// recording of a completed or failed run is reachable without a server.
	squashRun func(ctx context.Context, in doltsquash.RunInput) (doltsquash.RunResult, error)
	// squashRecover recovers the branches a dead or failed run left in one
	// database, with the cut now minus keep_days. A test points squashOpenDB at
	// a fake driver to see the statements it sends.
	squashRecover func(ctx context.Context, d *Daemon, db string, now time.Time, settings *agentconfig.SquashSettings) (*doltsquash.Recovery, error)
	// squashRetain runs the retention check on one database: the second
	// verification, and the drop of main-pre-squash and compact-base once
	// settings.Retain has elapsed since swappedAt. A test replaces it or points
	// squashOpenDB at a fake driver.
	squashRetain func(ctx context.Context, d *Daemon, db string, now, swappedAt time.Time, settings *agentconfig.SquashSettings) (doltsquash.RetainResult, error)
	// squashLedger is the run ledger one line is appended to. A test replaces
	// one of its operations so every way a line fails to land is reachable.
	squashLedger func(townRoot string) squashLedger
	// archiveAppend appends one gzip CSV member to an archive file and returns
	// only once the file is closed. A test injects one that observes the state
	// file while the member is written, proving the watermark moves after the
	// close and not before.
	archiveAppend func(path string, columns []string, rows [][]string) error
	// archiveMaxBatches is the per-cycle batch bound one export's loop stops
	// at; zero is maintenanceArchiveMaxBatchesPerExport. A test sets a small
	// bound so a loop that never runs dry stops in a few batches.
	archiveMaxBatches int
	// quiet is the quiet-window guard, re-checked before each database.
	quiet func(d *Daemon) (bool, string)
	// waitIdle waits for the landing passes in flight to end, with the gc's own
	// hold already taken, and reports whether they did within
	// maintenanceGCHoldBound. A fake answers without a wait.
	waitIdle func(d *Daemon, idle <-chan struct{}) bool
	// holdTimer starts the bound of waitIdle: the channel fires once after the
	// duration and the func stops it. A test returns a channel that is already
	// fired, or one that never fires, so the wait's timeout branch runs with no
	// real time passing.
	holdTimer func(time.Duration) (<-chan time.Time, func())
	// slotHolders lists the roles holding a container-gate slot.
	slotHolders func(townRoot string) ([]string, error)
	// workingPolecats lists polecats with a fresh "working" heartbeat. It
	// feeds the gc's log line only; it gates nothing (gt-mdejo).
	workingPolecats func(d *Daemon) ([]string, error)
	// dispatch runs fn off the calling goroutine: a gc cycle, which can hold
	// a --full gc for up to maintenanceGCTimeout per database and would freeze
	// the heartbeat inline (gt-uvxy), and the overdue-gc escalation, which
	// runs under the Dolt manager's lock and must not wait on gt escalate.
	dispatch func(fn func())
}

// maintenance returns d's maintenance seams with every unset one filled in
// with its production behavior.
func (d *Daemon) maintenance() maintenanceSeams {
	s := d.maint
	if s.now == nil {
		s.now = time.Now
	}
	if s.sleep == nil {
		s.sleep = time.Sleep
	}
	if s.pauseCurrent == nil {
		s.pauseCurrent = doltpause.Current
	}
	if s.pauseWrite == nil {
		// Claim refuses another actor's live marker (doltpause.ErrHeld).
		s.pauseWrite = func(townRoot string, m doltpause.Marker) error {
			return doltpause.Claim(townRoot, m, s.now())
		}
	}
	if s.pauseRemove == nil {
		s.pauseRemove = func(townRoot string) (bool, error) {
			return doltpause.RemoveOwned(townRoot, maintenancePauseActor)
		}
	}
	if s.escalate == nil {
		s.escalate = (*Daemon).escalate
	}
	if s.gcDatabases == nil {
		s.gcDatabases = discoverMaintenanceDatabases
	}
	if s.gcExternal == nil {
		s.gcExternal = (*Daemon).maintenanceGCExternal
	}
	if s.serverDatabases == nil {
		s.serverDatabases = (*Daemon).maintenanceServerDatabases
	}
	if s.mountInfo == nil {
		path := s.mountInfoPath
		if path == "" {
			path = procSelfMountinfo
		}
		s.mountInfo = func() (string, error) {
			b, err := os.ReadFile(path)
			return string(b), err
		}
	}
	if s.measure == nil {
		s.measure = maintenanceMeasure
	}
	if s.gcExec == nil {
		s.gcExec = func(ctx context.Context, d *Daemon, db string) error { return d.doltGCFull(ctx, db) }
	}
	if s.gcOpenDB == nil {
		s.gcOpenDB = func(dsn string) (*sql.DB, error) { return sql.Open("mysql", dsn) }
	}
	if s.backupRoot == nil {
		s.backupRoot = doltbackup.DefaultRoot
	}
	if s.backupExec == nil {
		s.backupExec = func(ctx context.Context, d *Daemon, db, dest string) error {
			return d.doltBackupSyncURL(ctx, db, dest)
		}
	}
	if s.backupCounts == nil {
		s.backupCounts = func(ctx context.Context, d *Daemon, db string) (doltbackup.RowCounts, error) {
			return d.doltBackupCounts(ctx, db)
		}
	}
	if s.archiveRead == nil {
		s.archiveRead = func(ctx context.Context, d *Daemon, db string, archived map[string]struct{}) ([]archiveCommit, error) {
			return d.doltArchiveLog(ctx, db, archived)
		}
	}
	if s.archiveEventsRead == nil {
		s.archiveEventsRead = func(ctx context.Context, d *Daemon, db, since string) (archiveEvents, error) {
			return d.doltArchiveEvents(ctx, db, since)
		}
	}
	if s.archiveOpenDB == nil {
		s.archiveOpenDB = func(dsn string) (*sql.DB, error) { return sql.Open("mysql", dsn) }
	}
	if s.countsOpenDB == nil {
		s.countsOpenDB = s.archiveOpenDB
	}
	if s.squashOpenDB == nil {
		s.squashOpenDB = func(dsn string) (*sql.DB, error) { return sql.Open("mysql", dsn) }
	}
	if s.squashRun == nil {
		s.squashRun = doltsquash.Run
	}
	if s.squashRecover == nil {
		s.squashRecover = func(ctx context.Context, d *Daemon, db string, now time.Time, settings *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
			return d.recoverSquashDatabase(ctx, db, now, settings)
		}
	}
	if s.squashRetain == nil {
		s.squashRetain = func(ctx context.Context, d *Daemon, db string, now, swappedAt time.Time, settings *agentconfig.SquashSettings) (doltsquash.RetainResult, error) {
			return d.retainSquashDatabase(ctx, db, now, swappedAt, settings)
		}
	}
	if s.squashLedger == nil {
		s.squashLedger = newSquashLedger
	}
	if s.archiveAppend == nil {
		s.archiveAppend = appendArchiveTable
	}
	if s.archiveMaxBatches == 0 {
		s.archiveMaxBatches = maintenanceArchiveMaxBatchesPerExport
	}
	if s.quiet == nil {
		s.quiet = (*Daemon).maintenanceQuiet
	}
	if s.waitIdle == nil {
		s.waitIdle = (*Daemon).maintenanceGCWaitIdle
	}
	if s.holdTimer == nil {
		s.holdTimer = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTimer(d)
			return t.C, func() { t.Stop() }
		}
	}
	if s.slotHolders == nil {
		s.slotHolders = maintenanceSlotHolders
	}
	if s.workingPolecats == nil {
		s.workingPolecats = (*Daemon).workingPolecats
	}
	if s.dispatch == nil {
		s.dispatch = func(fn func()) { go fn() }
	}
	return s
}
