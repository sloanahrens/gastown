package daemon

import (
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/doltbackup"
)

// maintenanceCatchUpAge is how old a Dolt backup may be before the catch-up gc
// treats it as no cover: the nightly window's day plus its own length, so a
// backup this old means the daemon missed a night (gt-wne04). A backup past
// this age covers no database (catchUpBackedUp) and the gc waits for a fresh
// one.
const maintenanceCatchUpAge = 24*time.Hour + maintenanceWindowLength

// maintenanceCatchUpRetry is the shortest gap between two catch-up gc
// attempts. The check fires every 5 minutes, so without this a failing gc
// would rerun and re-escalate on every tick (gt-uux5b).
const maintenanceCatchUpRetry = 6 * time.Hour

// maintenanceCatchUpGCAge is how stale a database's last patrol gc may be,
// outside the window, before the catch-up gc runs that database: the weekly
// interval plus a missed window of slack. A database with no recorded gc is
// due. The old-gen trigger is not consulted out of window — the option removed
// is the one that fires on growth, and the window remains where a gc runs on
// schedule (gt-uux5b).
const maintenanceCatchUpGCAge = 8 * 24 * time.Hour

// catchUpGCUnreadable reports a backup root or backup list the catch-up gc
// cannot read. That is not "no backup": the gc cannot tell whether one covers
// it, so it escalates once per maintenanceCatchUpRetry instead of failing
// closed in silence.
func (d *Daemon) catchUpGCUnreadable(now time.Time, what string) {
	d.catchUpGCAttemptAt.Store(now.UnixNano())
	d.logger.Printf("scheduled_maintenance: catch-up gc: cannot tell the newest backup's age: %s", what)
	d.maintenance().escalate(d, "scheduled_maintenance", fmt.Sprintf(
		"scheduled_maintenance: cannot read the Dolt backups, so the catch-up gc cannot tell a backup covers it: %s", what))
}

// catchUpGCDue lists the databases a catch-up gc should run: those with no
// recorded gc, or a last one older than maintenanceCatchUpGCAge. The weekly and
// old-gen triggers are not consulted — a database this stale is already past
// the weekly interval, and growth alone is what the window is for.
func catchUpGCDue(now time.Time, databases []string, st maintenanceGCState) []string {
	var due []string
	for _, db := range databases {
		if last := st.LastGC[db]; last.IsZero() || now.Sub(last) >= maintenanceCatchUpGCAge {
			due = append(due, db)
		}
	}
	return due
}

// catchUpBackedUp splits the databases a catch-up gc is about to take into the
// ones a backup covers and the ones it does not. A database is ready only when
// a backup holds it and that backup is younger than maintenanceCatchUpAge: the
// age applied to the newest backup says a backup ran, not that it holds the
// database in question. The catch-up reuses a backup that may predate a
// database created since, so gc'ing one with no backup of it is exactly what
// the backup-first rule exists to prevent (gt-i95fv). The window has no such
// gap: it gc's over the databases tonight's backup reports holding
// (gcWindowBackedUp, gt-gd75is). A backup that is absent, one past the age and
// one holding something else all land in unbacked: skip that database and let
// the rest of the pass run.
func catchUpBackedUp(now time.Time, root string, due []string) (ready, unbacked []string) {
	for _, db := range due {
		b, ok, err := doltbackup.LastFor(root, db)
		if err != nil || !ok || b.Age(now) >= maintenanceCatchUpAge {
			unbacked = append(unbacked, db)
			continue
		}
		ready = append(ready, db)
	}
	return ready, unbacked
}

// maybeCatchUpGC runs the gc outside the window for the databases whose last gc
// is older than maintenanceCatchUpGCAge (gt-uux5b). It exists for the town
// whose windows kept deferring — 03:00 is the hour the town is asleep or down,
// and a database can wait weeks on "daemon has work in flight" alone — so it
// runs the very cycle the window runs (maintenanceGCCycle, unchanged) once the
// hard-hold guard the window's cycle re-checks per database allows it and a
// backup younger than maintenanceCatchUpAge is on disk. That age is the whole
// backup's, not one database's: the gc is per database, so each database it
// takes also needs a backup holding it (catchUpBackedUp, gt-i95fv), and one the
// backup does not hold — created since the last nightly backup — waits for a
// pass that has one.
// The backup still comes first: the gc never runs without one.
//
// Fail closed. A window that does not parse, a database list the server cannot
// give, an unreadable state file, a quiet probe that cannot answer or a backup
// older than the catch-up age all mean no gc; the check fires every 5 minutes,
// so a deferral simply retries on a later tick. Only a cycle that ran to its
// end sets the retry gap, and only a failed one escalates (maintenanceGCCycle
// does that). An external server's list sets the gap too when it fails or
// finds nothing due, so the server is asked once per gap, not every tick.
// Nothing here counts toward the skipped-window streak and nothing sets the
// cycle-completion time the window folds into lastMaintenanceRun: the next
// window still takes its own backup and runs its own gc.
func (d *Daemon) maybeCatchUpGC(now time.Time, external bool) {
	if d.maintenanceGCRunning.Load() {
		// A window run or another catch-up gc holds the cycle.
		return
	}
	if last := d.catchUpGCAttemptAt.Load(); last != 0 && now.Sub(time.Unix(0, last)) < maintenanceCatchUpRetry {
		return
	}
	// A standby (the town ESTOP or a Waned Ring) starts no catch-up gc.
	reason := d.standbyReason(now)
	d.logStandby(&d.standbyMaintenance, "scheduled_maintenance", reason)
	if reason != "" {
		return
	}
	// A backup root or backup list it cannot read escalates once per retry gap.
	// A backup that is missing or too old is silent: the reconciler's cycle
	// takes the backup that puts one there, so the gc waits for a later tick.
	s := d.maintenance()
	root, err := s.backupRoot()
	if err != nil {
		d.catchUpGCUnreadable(now, fmt.Sprintf("backup root: %v", err))
		return
	}
	newest, ok, err := doltbackup.Newest(root)
	if err != nil {
		d.catchUpGCUnreadable(now, fmt.Sprintf("reading backups: %v", err))
		return
	}
	if !ok || newest.Age(now) >= maintenanceCatchUpAge {
		return
	}
	// The due rule here is weekly already (catchUpGCDue), so an external
	// server — the pod, whose data dir is the Mac's — changes only the list's
	// source: the server names its databases over SQL, as the backup does
	// (gt-lc16x3).
	dataDir := d.maintenanceDataDir()
	localDataDir := !external
	var databases []string
	if localDataDir {
		databases, err = s.gcDatabases(dataDir)
	} else {
		databases, err = s.serverDatabases(d)
	}
	// A list over SQL is asked once per maintenanceCatchUpRetry, not on every
	// tick: a list that fails, finds no database or finds none due starts the
	// gap, so a fresh backup does not cost a server round trip every 5 minutes
	// (gt-05bwxa). A due database that the backup split or the quiet guard
	// defers below does not start it, and is retried on the next tick.
	if err != nil || len(databases) == 0 {
		if !localDataDir {
			d.catchUpGCAttemptAt.Store(now.UnixNano())
		}
		return
	}
	st, err := loadMaintenanceGCState(d.config.TownRoot)
	if err != nil {
		// Unlike the window's cycle, which treats unreadable state as "never
		// gc'd", the catch-up cannot tell which databases are due: no gc.
		d.logger.Printf("scheduled_maintenance: catch-up gc skipped: cannot read %s: %v", maintenanceGCStateFileName, err)
		return
	}
	due := catchUpGCDue(now, databases, st)
	if len(due) == 0 {
		// Nothing stale: an external server is not asked again until the gap
		// has passed (gt-05bwxa).
		if !localDataDir {
			d.catchUpGCAttemptAt.Store(now.UnixNano())
		}
		return
	}
	// A fresh backup on disk is not a backup of a database created after it: a
	// database no backup holds is logged and skipped, and the rest still run
	// (gt-i95fv).
	due, unbacked := catchUpBackedUp(now, root, due)
	if len(unbacked) > 0 {
		d.logger.Printf("scheduled_maintenance: catch-up gc skips %d database(s) no backup younger than %v holds: %s",
			len(unbacked), maintenanceCatchUpAge, strings.Join(unbacked, ", "))
	}
	if len(due) == 0 {
		return
	}
	// The full guard, asked once before the cycle so a busy town is logged as
	// waiting rather than as a dispatched cycle that only deferred; the cycle
	// re-checks it per database.
	if quiet, why := s.quiet(d); !quiet {
		d.logger.Printf("scheduled_maintenance: catch-up gc deferred: %s", why)
		return
	}
	if !d.maintenanceGCRunning.CompareAndSwap(false, true) {
		return
	}
	d.logger.Printf("scheduled_maintenance: catch-up gc outside the window: %d database(s) past %v since their last gc: %s",
		len(due), maintenanceCatchUpGCAge, strings.Join(due, ", "))
	s.dispatch(func() {
		defer d.maintenanceGCRunning.Store(false)
		res := d.maintenanceGCCycle(due, dataDir, localDataDir)
		d.logger.Printf("scheduled_maintenance: catch-up gc cycle %s", res.outcome)
		if res.outcome == gcOutcomeDeferred {
			// The town went busy behind the guard. The next 5-minute tick
			// retries, as the window's own deferral does, so the throttle
			// stays reserved for a run that failed.
			return
		}
		if res.outcome == gcOutcomeInterrupted {
			// A shutdown is not an attempt: leave the throttle alone.
			return
		}
		d.catchUpGCAttemptAt.Store(d.maintenance().now().UnixNano())
	})
}
