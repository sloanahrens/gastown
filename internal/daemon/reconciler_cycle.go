package daemon

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doltbackup"
	"github.com/steveyegge/gastown/internal/estop"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// reconcilerPlan is a maintenance cycle decision: the duties the cycle may
// start for, whether a standby makes it backup-only, and the standby reason
// that made it so.
type reconcilerPlan struct {
	Duties     []string
	BackupOnly bool
	Standby    string
}

// reconcilerCyclePlan returns a maintenance cycle's decision for now: the due
// duties a cycle may start for, whether a standby makes it backup-only, and the
// standby reason. The guards run in order: a shadow patrol names nothing; a
// running maintenance gc names nothing; a standby names nothing under the boot
// gate (infrastructure not answering) and is backup-only — the backup-class
// duties, never a gc — under a town ESTOP or a Waned Ring; otherwise the
// town_state duty is judged with townStateNightlyRoot's error, so a duty whose
// root cannot be read is left out. It starts nothing (gt-y9xml3, gt-vejzoo).
func (d *Daemon) reconcilerCyclePlan(now time.Time, obs []reconcile.Observation) reconcilerPlan {
	if d.reconcilerShadow() {
		return reconcilerPlan{}
	}
	if d.maintenanceGCRunning.Load() {
		return reconcilerPlan{}
	}
	reason, bootGate := d.standbyState(now)
	if bootGate {
		return reconcilerPlan{}
	}
	_, rootErr := d.townStateNightlyRoot()
	plan := reconcilerPlan{BackupOnly: reason != "", Standby: reason}
	for _, duty := range reconcilerDueDuties(obs, rootErr) {
		if plan.BackupOnly && isGCDuty(duty) {
			continue
		}
		plan.Duties = append(plan.Duties, duty)
	}
	return plan
}

// reconcilerShadow reports whether the reconciler patrol only judges and logs:
// a rehearsal daemon always does, and otherwise the Reconciler block's shadow
// setting does, read as runReconciler reads it. A rehearsal daemon is one
// started with --skip-build-checkout (SkipBuildCheckout, set only by the
// container entrypoint's rehearsal pod), so its pass never plans or starts a
// maintenance cycle. No block at all reads shadow.
func (d *Daemon) reconcilerShadow() bool {
	if d.config.SkipBuildCheckout {
		return true
	}
	if pc := d.patrol(); pc != nil && pc.Patrols != nil {
		return pc.Patrols.Reconciler.ParseShadow()
	}
	return true
}

// reconcilerDueDuties returns, in input order, the duties a maintenance cycle
// can fix and that are due or overdue: backup, archive, a gc of one database,
// and town_state only when its root is readable (townStateRootErr is nil),
// since a town_state duty overdue because its root is unset cannot be fixed by
// a cycle. An ok or unknown verdict, and any other duty name, is left out.
func reconcilerDueDuties(obs []reconcile.Observation, townStateRootErr error) []string {
	var due []string
	for _, o := range obs {
		if o.Verdict != reconcile.VerdictDue && o.Verdict != reconcile.VerdictOverdue {
			continue
		}
		if !reconcilerCycleFixes(o.Duty, townStateRootErr) {
			continue
		}
		due = append(due, o.Duty)
	}
	return due
}

// reconcilerCycleFixes reports whether a maintenance cycle can fix a duty with
// this name: backup, archive, a gc of one database, or town_state when its root
// error is nil. GC observations carry their database after a colon
// (reconcile.GCObservations); a bare gc is a duty-wide unknown the cycle cannot
// act on.
func reconcilerCycleFixes(duty string, townStateRootErr error) bool {
	switch duty {
	case config.ReconcilerDutyBackup, config.ReconcilerDutyArchive:
		return true
	case config.ReconcilerDutyTownState:
		return townStateRootErr == nil
	}
	return isGCDuty(duty)
}

// isGCDuty reports whether duty names a gc of one database: the gc prefix, a
// colon and at least one character after it. A bare gc is a duty-wide unknown.
func isGCDuty(duty string) bool {
	db, found := strings.CutPrefix(duty, config.ReconcilerDutyGC+":")
	return found && db != ""
}

// reconcilerStartCycle starts a maintenance cycle for the due duties
// reconcilerCyclePlan names that reconcilerStartable may start, and reports
// whether it dispatched one. The plan's backup-only flag travels with those
// duties, and after the plan it may only tighten: one estop.IsActive read right
// before the dispatch makes the cycle backup-only when an ESTOP was raised
// after the plan, while a cleared ESTOP, a Ring or the boot gate never undo the
// plan's flag, since only the plan reads them (gt-2ld8e9). The observations
// keep their verdict, so a parked duty still reads due in the record. It
// releases acknowledged parks before it reads them; a failed release is logged
// and its parks stand. It holds
// maintenanceGCRunning from the list through the dispatch: releasing it before
// dispatchMaintenanceGC lets another starter take it and reports a cycle that
// never ran (gt-5x01ng). While it holds the flag it names itself in
// maintenanceFlagHolder. A failed list clears the name, releases the flag and
// starts nothing.
//
// A duty tonight's backup night already settles — backup, and the gc of a
// database the night does not hold — starts no cycle, since the night is
// written once and the cycle would copy nothing; it is logged as left and,
// when nothing else keeps the cycle wanted, it starts nothing (gt-cvmsmd). A
// backupRoot error leaves the duties unchanged: the cycle's own backup step
// then fails and parks them. A held flag is named once per holder when the
// patrol is live and a duty is due; the latch forgets it on release (gt-y93ft9).
// An update Job the cluster still runs holds the start before the flag is taken,
// and nothing is marked, so the duties stay due (updateRunHold).
func (d *Daemon) reconcilerStartCycle(now time.Time, obs []reconcile.Observation) bool {
	if !d.maintenanceGCRunning.Load() {
		d.flagHeldLog.forget("maintenance_flag")
	} else if !d.reconcilerShadow() {
		_, rootErr := d.townStateNightlyRoot()
		if len(reconcilerDueDuties(obs, rootErr)) > 0 {
			holder, _ := d.maintenanceFlagHolder.Load().(string)
			if holder == "" {
				holder = "another maintenance task" // an unnamed take stores no name
			}
			d.flagHeldLog.logAs(d.logger.Printf, "maintenance_flag", holder,
				fmt.Sprintf("scheduled_maintenance: the maintenance flag is held by %s — skipping this tick", holder))
		}
	}
	plan := d.reconcilerCyclePlan(now, obs)
	duties := plan.Duties
	backupOnly := plan.BackupOnly
	if len(duties) == 0 {
		return false
	}
	if err := d.releaseAckedDuties(); err != nil {
		d.logger.Printf("reconciler: %v", err)
	}
	duties, err := d.reconcilerStartable(duties)
	if err != nil {
		d.logger.Printf("reconciler: no maintenance cycle: %v", err)
		return false
	}
	if len(duties) == 0 {
		return false
	}
	root, err := d.maintenance().backupRoot()
	if err != nil {
		d.logger.Printf("reconciler: cannot read the backup root to check tonight's night: %v; the backup step decides", err)
	} else {
		held, taken := doltbackup.Held(root, now)
		var left []string
		duties, left = reconcilerNightDuties(duties, held, taken)
		if len(left) > 0 {
			d.logger.Printf("reconciler: not starting for %s: tonight's backup night is already on disk and is written once", strings.Join(left, ", "))
		}
		if len(duties) == 0 {
			return false
		}
	}
	if hold := d.updateRunHold(now); hold != "" {
		d.flagHeldLog.logAs(d.logger.Printf, "update_run_hold", hold,
			"scheduled_maintenance: "+hold)
		return false
	}
	d.flagHeldLog.forget("update_run_hold")
	if !d.maintenanceGCRunning.CompareAndSwap(false, true) {
		return false
	}
	d.maintenanceFlagHolder.Store(maintenanceGCHolder)
	databases, localDataDir, err := d.reconcilerCycleList()
	if err != nil {
		d.maintenanceFlagHolder.CompareAndSwap(maintenanceGCHolder, "")
		d.maintenanceGCRunning.Store(false)
		d.logger.Printf("reconciler: no maintenance cycle: %v", err)
		if plan.BackupOnly && !localDataDir {
			// An external server's list is the whole backup's database set,
			// and a standby is when nobody reads the log: a failed or empty
			// one escalates, as the old standby path did. The wrapper's cause
			// is nil for the empty list, which externalDatabasesError names
			// as a server serving no databases (gt-jgtk0c).
			d.maintenanceBackupFailed(externalDatabasesError(nil, errors.Unwrap(err)), "")
		}
		return false
	}
	d.holdDuties(duties)
	if !backupOnly && estop.IsActive(d.config.TownRoot) {
		backupOnly = true
		d.logger.Printf("reconciler: ESTOP raised after the plan; dispatching backup-only")
	}
	d.dispatchMaintenanceGC(databases, localDataDir, backupOnly)
	switch {
	case plan.BackupOnly:
		d.logger.Printf("reconciler: started the maintenance cycle (backup-only, standing by: %s): %s", plan.Standby, strings.Join(duties, ", "))
	case backupOnly:
		d.logger.Printf("reconciler: started the maintenance cycle (backup-only, ESTOP raised after the plan): %s", strings.Join(duties, ", "))
	default:
		d.logger.Printf("reconciler: started the maintenance cycle: %s", strings.Join(duties, ", "))
	}
	return true
}

// reconcilerCycleList lists the databases a due-duty cycle runs over, through
// backupDatabases for the one gcExternal answer it reads. An external answer is
// logged once with its reason, when the daemon has a logger: the list comes
// from the server and the gc runs over SQL, due weekly only. localDataDir is
// the negation of that answer. A list error is returned wrapped; an empty list
// is an error too. It starts nothing and does not touch maintenanceGCRunning
// (gt-q51bzr).
func (d *Daemon) reconcilerCycleList() (databases []string, localDataDir bool, err error) {
	external, why := d.maintenance().gcExternal(d)
	localDataDir = !external
	if !localDataDir && d.logger != nil {
		d.logger.Printf("reconciler: %s — listing the databases from the server; the gc runs over SQL, due weekly only", why)
	}
	databases, err = d.backupDatabases(external)
	if err != nil {
		return nil, localDataDir, fmt.Errorf("listing the databases the due-duty cycle runs over: %w", err)
	}
	if len(databases) == 0 {
		return nil, localDataDir, errors.New("the due-duty cycle found no databases to run over")
	}
	return databases, localDataDir, nil
}
