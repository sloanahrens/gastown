package daemon

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/update"
)

// scheduled_maintenance is the town's one Dolt GC actor (gt-8z769.3): the
// reconciler starts a cycle when a duty is due, and a maintenance request no
// longer runs one — the tick answers it retired (gt-vlmlus). A cycle runs
// CALL dolt_gc('--full') on each database that is due — weekly, or sooner when
// its old generation grew more than 20% since its last gc (maintenance_gc.go).
// Nothing else in gt runs a manual gc, and nothing rewrites history: flatten is
// an offline operator procedure (docs/dolt-history-offline.md). Dolt's own
// auto-GC stays on.
//
// Before the gc, the same cycle appends each database's new dolt_log commits
// and events rows to the history archive (scheduled_maintenance_archive.go,
// gt-7nxj4) and takes the nightly backup of every database to
// ~/gt-backups/dolt (maintenance_backup.go, gt-8z769.5); the gc runs only once
// that night's backup is on disk.
//
// The tick otherwise serves the catch-up checks and the requests that start no
// cycle: the stale-gc check (maintenance_gc_stale.go), the daily squash check
// (maintenance_squash.go), an archive-now request
// (scheduled_maintenance_archive_request.go), the retired-request answer
// (maintenance_request.go) and the standby block, which defers the request and
// takes the night's backup.

const (
	// defaultMaintenanceCheckInterval is how often the daemon runs the
	// maintenance tick: it serves requests and the catch-up checks.
	defaultMaintenanceCheckInterval = 5 * time.Minute

	// maintenanceCycleGap is the minimum time between two completed cycles:
	// one per night. Slightly under 24h so a cycle started by the reconciler
	// keeps to the nightly schedule. Which databases a cycle gc's is decided
	// per database (shouldGCDatabase); the cycle itself only measures.
	maintenanceCycleGap = 20 * time.Hour
)

// maintenanceCheckInterval returns the check interval (5m). It is internal:
// the patrol only needs to poll often enough to serve requests and run its checks.
func maintenanceCheckInterval(config *DaemonPatrolConfig) time.Duration {
	return defaultMaintenanceCheckInterval
}

// deprecatedMaintenanceKeys names the retired scheduled_maintenance keys a
// config still sets: none starts the cycle and none is read for a deferral.
func deprecatedMaintenanceKeys(config *DaemonPatrolConfig) []string {
	if config == nil || config.Patrols == nil || config.Patrols.ScheduledMaintenance == nil {
		return nil
	}
	mc := config.Patrols.ScheduledMaintenance
	var keys []string
	if mc.Interval != "" {
		keys = append(keys, "interval")
	}
	if mc.Threshold != nil {
		keys = append(keys, "threshold")
	}
	if mc.Mode != "" {
		keys = append(keys, "mode")
	}
	if mc.GCMinBytes != nil {
		keys = append(keys, "gc_min_bytes")
	}
	if mc.GCGrowthRatio != nil {
		keys = append(keys, "gc_growth_ratio")
	}
	if mc.Window != "" {
		keys = append(keys, "window")
	}
	return keys
}

// shouldRunMaintenanceCycle reports whether a cycle is due: none has completed
// yet, or the last one is at least maintenanceCycleGap old.
func shouldRunMaintenanceCycle(now, lastRun time.Time) bool {
	return lastRun.IsZero() || now.Sub(lastRun) >= maintenanceCycleGap
}

// runScheduledMaintenance serves the maintenance requests. A tick with no
// request starts no cycle: the reconciler starts one when a duty is due
// (gt-usb54k). The stale-gc alerts are settled first on every tick
// (maintenance_gc_stale.go); an archive-now request is served only after that
// check. A maintenance request is answered failed as retired and runs no cycle
// (maintenance_request.go, gt-vlmlus). An archive-now request runs only the
// history archive pass and answers it
// (scheduled_maintenance_archive_request.go).
func (d *Daemon) runScheduledMaintenance() {
	pc := d.patrol()
	files := osRequestFiles{}
	dir := update.Dir(d.config.TownRoot)

	// The archive-now request runs the history archive pass and nothing else,
	// so a tick serving one returns before any cycle work. A malformed or
	// invalid-id archive request is settled and the tick carries on as if there
	// were none; an unreadable one is left for the next tick. The request is
	// served after the stale-gc check below, so it rides the tick like every
	// other request.
	archiveRequest, archiveRequested, err := readArchiveRequest(files, dir)
	switch {
	case errors.Is(err, errMalformedRequest):
		d.dropUnanswerableRequest(files, archiveRequestPath(dir), "archive", err)
	case errors.Is(err, errInvalidRunID):
		d.answerInvalidArchiveRequest(files, dir, err)
	case err != nil:
		d.logger.Printf("scheduled_maintenance: WARNING: %v — leaving the archive request for the next tick", err)
	}

	request, requested, err := readMaintenanceRequest(files, dir)
	switch {
	case errors.Is(err, errMalformedRequest):
		d.dropMalformedRequest(files, dir, err)
		requested = false
	case errors.Is(err, errInvalidRunID):
		d.answerInvalidRequest(files, dir, err)
		requested = false
	case err != nil:
		// A request that cannot be read is not a missing one: leave it for the
		// next tick, and let this tick do only its scheduled work.
		d.logger.Printf("scheduled_maintenance: WARNING: %v — leaving the request for the next tick", err)
		requested = false
	}

	if !d.isPatrolActive("scheduled_maintenance") {
		if requested {
			d.answerRequest(request, gcOutcomeFailed, "the scheduled_maintenance patrol is not active")
		}
		if archiveRequested {
			d.answerArchive(archiveRequest, "failed", "the scheduled_maintenance patrol is not active")
		}
		return
	}

	now := d.maintenance().now()

	// The external-server answer is read once per tick, here, and the branches
	// below take this one answer, so the stale-gc check and the standby backup
	// agree about where the Dolt server is.
	external, _ := d.maintenance().gcExternal(d)
	// The stale-gc check takes the tick's database list from this one reading,
	// so an external server is listed once per tick.
	list := sync.OnceValues(func() ([]string, error) { return d.backupDatabases(external) })

	// The stale-gc check rides every tick: the failure it exists for is a gc
	// that never runs at all, which a check gated on a cycle would sleep through
	// (gt-2l9zd). It reads the state file.
	d.checkStaleMaintenanceGC(now, list)

	// The daily squash check rides every tick too, and keeps its own daily
	// gate: it reads the backup and Dolt numbers and is not tied to the
	// quiet-window guard, because a reading taken only in a quiet instant would
	// almost never be taken (gt-y6ovz). The block it is built from decides
	// whether any of it runs (maintenance_squash.go).
	d.triggerSquashCheck()

	// An archive-now request runs the history archive pass and nothing else,
	// and returns before any cycle work. It is reached only after the
	// stale-gc check above, so a tick that serves one still settles the
	// stale-gc alerts.
	if archiveRequested {
		d.serveArchiveRequest(archiveRequest)
		return
	}

	// The retired-keys warning logs on every tick that gets this far, once per
	// distinct key set, so a changed set logs again (gt-o5qf65).
	if keys := deprecatedMaintenanceKeys(pc); len(keys) > 0 {
		joined := strings.Join(keys, ",")
		d.deprecatedMaintenanceLog.logAs(d.logger.Printf, "deprecated_keys", joined,
			fmt.Sprintf("scheduled_maintenance: WARNING: deprecated config — patrols.scheduled_maintenance.{%s} "+
				"do not start the cycle; the reconciler starts it when a duty is due", joined))
	}

	// A tick with no request starts no cycle: the reconciler starts one when a
	// duty is due (gt-usb54k).
	if !requested {
		return
	}

	// A gc cycle runs on its own goroutine; fold its completion time into
	// lastMaintenanceRun here, on the loop goroutine that owns the field.
	if finished := d.maintenanceGCFinishedAt.Swap(0); finished != 0 {
		if at := time.Unix(0, finished); at.After(d.lastMaintenanceRun) {
			d.lastMaintenanceRun = at
		}
	}

	// A standby (the town ESTOP or a Waned Ring) starts no gc, but the
	// night's backup still runs (startStandbyBackup). A request is answered
	// deferred at once instead of being left to the job's timeout.
	reason := d.standbyReason(now)
	d.logStandby(&d.standbyMaintenance, "scheduled_maintenance", reason)
	if reason != "" {
		if requested {
			d.deferRequest(request, reason)
		}
		d.startStandbyBackup(external)
		return
	}

	// A maintenance request runs no cycle at any hour: the reconciler starts
	// every cycle when a duty is due, so the request is answered failed as
	// retired and the job waiting on it stops waiting (gt-vlmlus).
	d.answerRequest(request, gcOutcomeFailed, "the maintenance request is retired: the reconciler starts the cycle when a duty is due")
	d.logger.Printf("scheduled_maintenance: the maintenance request for run %s is retired: the reconciler starts the cycle when a duty is due", request.RunID)
}

// The nightly town-state backup (gt-5dgbcy): the cycle takes one verified night
// (town_state_nightly.go) after the Dolt backup step, so the town's
// configuration is copied off the pod even on a night the Dolt copy failed. The
// two copies are independent: the Dolt one may be deferred, interrupted or
// failed without costing the town-state one its night.

const alertKeyTownStateNightly = "town_state_backup:nightly"

// errTownStateNightlyOff reports a setting that is present and empty: the step
// is off by the operator's choice, which is logged once a day, not alerted.
var errTownStateNightlyOff = errors.New("town_state_backup_root is explicitly empty")

// townStateNightlyOutcome is what one maintenance cycle's town-state step took.
type townStateNightlyOutcome int

const (
	// townStateNightlyOff: the setting is present and empty; nothing was due.
	townStateNightlyOff townStateNightlyOutcome = iota
	// townStateNightlyDone: the night was written, or one already existed.
	townStateNightlyDone
	// townStateNightlyFailed: the root could not be read or the night failed,
	// and the alert was raised.
	townStateNightlyFailed
)

// townStateNightlyRoot returns the directory the nightly town-state backup
// writes into. A config with no scheduled_maintenance section is an error
// rather than the off state: a town whose section is missing would otherwise
// keep no backup and say nothing (gt-5dgbcy). So is a present section whose
// town_state_backup_root key is absent: only an explicit empty string is the
// operator's off state, and a root nobody set must alert rather than pass as
// off. A relative root is refused for the reason ParseArchiveDir refuses one:
// resolved against the daemon's working directory it writes a backup nobody
// can find.
func (d *Daemon) townStateNightlyRoot() (string, error) {
	pc := d.patrol()
	if pc == nil || pc.Patrols == nil || pc.Patrols.ScheduledMaintenance == nil {
		return "", fmt.Errorf("the scheduled_maintenance patrol config is absent, so %s has no value",
			config.MaintenanceTownStateBackupRootKey)
	}
	setting := pc.Patrols.ScheduledMaintenance.TownStateBackupRoot
	if setting == nil {
		return "", fmt.Errorf("%s is unset: set it to an absolute path, or to \"\" to turn the nightly backup off",
			config.MaintenanceTownStateBackupRootKey)
	}
	root := strings.TrimSpace(*setting)
	if root == "" {
		return "", errTownStateNightlyOff
	}
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("%s = %q: want an absolute path", config.MaintenanceTownStateBackupRootKey, root)
	}
	return filepath.Clean(root), nil
}

// runTownStateBackupStep takes the night's town-state backup at now and reports
// what it took. A failure is alerted here rather than returned: the maintenance
// cycle has no caller that could retry it, and the alert under
// town_state_backup:nightly is what the overseer acts on. A repeat firing the
// same night counts an occurrence on the open alert instead of filing another.
func (d *Daemon) runTownStateBackupStep(now time.Time) townStateNightlyOutcome {
	root, err := d.townStateNightlyRoot()
	switch {
	case errors.Is(err, errTownStateNightlyOff):
		// Keyed by date: a town whose cycle runs twice in one day says it once,
		// and the next day says it again.
		d.townStateNightlyLog.logAs(d.logger.Printf, "off", now.Format(time.DateOnly),
			fmt.Sprintf("scheduled_maintenance: town-state backup is off: %s is explicitly empty",
				config.MaintenanceTownStateBackupRootKey))
		// Off is the operator's choice, so both alerts are settled on every off
		// run: an alert raised on an earlier night must not outlive turning the
		// step off on purpose. An off step never exports, so it would never clear
		// the config-omitted alert any other way (gt-agg7vo).
		d.clearAlerts("the nightly town-state backup is off: "+
			config.MaintenanceTownStateBackupRootKey+" is explicitly empty",
			alertKeyTownStateNightly, alertKeyTownStateConfigOmitted)
		return townStateNightlyOff
	case err != nil:
		d.townStateNightlyAlert(err)
		return townStateNightlyFailed
	}
	step := d.townStateNightlyStep
	if step == nil {
		step = d.maintenanceTownStateBackup
	}
	if err := step(root, now); err != nil {
		d.townStateNightlyAlert(err)
		return townStateNightlyFailed
	}
	d.clearAlerts("the nightly town-state backup ran clean", alertKeyTownStateNightly)
	return townStateNightlyDone
}

// townStateNightlyAlert logs err and raises the step's alert, naming the setting
// to fix as the other maintenance alerts name theirs.
func (d *Daemon) townStateNightlyAlert(err error) {
	d.logger.Printf("scheduled_maintenance: WARNING: town-state nightly backup: %v", err)
	d.escalateAlert(alertKeyTownStateNightly, "scheduled_maintenance",
		fmt.Sprintf("the nightly town-state backup did not run: %v", err))
}
