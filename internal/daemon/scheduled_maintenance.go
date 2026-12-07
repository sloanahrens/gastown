package daemon

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/update"
)

// scheduled_maintenance is the town's one Dolt GC actor (gt-8z769.3): in the
// configured window it runs CALL dolt_gc('--full') on each database that is
// due — weekly, or sooner when its old generation grew more than 20% since its
// last gc (maintenance_gc.go). Nothing else in gt runs a manual gc, and
// nothing rewrites history: flatten is an offline operator procedure
// (docs/dolt-history-offline.md). Dolt's own auto-GC stays on.
//
// Before the gc, the same window appends each database's new dolt_log commits
// and events rows to the history archive (scheduled_maintenance_archive.go,
// gt-7nxj4) and takes the nightly backup of every database to
// ~/gt-backups/dolt (maintenance_backup.go, gt-8z769.5); the gc runs only once
// that night's backup is on disk.

const (
	// defaultMaintenanceCheckInterval is how often the daemon checks if it's
	// within the maintenance window. Short interval (5 min) ensures we don't
	// miss a narrow window, but the actual maintenance only runs once per window.
	defaultMaintenanceCheckInterval = 5 * time.Minute

	// maintenanceCycleGap is the minimum time between two completed cycles:
	// one per daily window. Slightly under 24h so the run time cannot drift
	// out of a one-hour window. Which databases a cycle gc's is decided per
	// database (shouldGCDatabase); the cycle itself only measures.
	maintenanceCycleGap = 20 * time.Hour
)

// maintenanceCheckInterval returns the check interval (5m). It is internal:
// the patrol only needs to poll often enough to catch the window.
func maintenanceCheckInterval(config *DaemonPatrolConfig) time.Duration {
	return defaultMaintenanceCheckInterval
}

// maintenanceWindow returns the configured window start time (HH:MM), or empty string.
func maintenanceWindow(config *DaemonPatrolConfig) string {
	if config != nil && config.Patrols != nil && config.Patrols.ScheduledMaintenance != nil {
		return config.Patrols.ScheduledMaintenance.Window
	}
	return ""
}

// parseWindowTime parses an HH:MM string and returns the hour and minute.
func parseWindowTime(window string) (hour, minute int, err error) {
	parts := strings.SplitN(window, ":", 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid window format %q: expected HH:MM", window)
	}
	hour, err = strconv.Atoi(parts[0])
	if err != nil || hour < 0 || hour > 23 {
		return 0, 0, fmt.Errorf("invalid hour in window %q: expected 0-23", window)
	}
	minute, err = strconv.Atoi(parts[1])
	if err != nil || minute < 0 || minute > 59 {
		return 0, 0, fmt.Errorf("invalid minute in window %q: expected 0-59", window)
	}
	return hour, minute, nil
}

// maintenanceWindowLength is how long the maintenance window stays open after
// its configured HH:MM start.
const maintenanceWindowLength = time.Hour

// maintenanceWindowBounds returns the start and end of the window containing
// now, or of now's day's window when none is open. A window that starts late
// in the evening runs past midnight, so yesterday's window is checked first.
// Both isInMaintenanceWindow and maintenanceWindowEnd derive from it, so the
// deferral streak can never disagree with the window it counts.
func maintenanceWindowBounds(now time.Time, window string) (start, end time.Time, err error) {
	hour, minute, err := parseWindowTime(window)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	prev := time.Date(now.Year(), now.Month(), now.Day()-1, hour, minute, 0, 0, now.Location())
	if now.Before(prev.Add(maintenanceWindowLength)) && !now.Before(prev) {
		return prev, prev.Add(maintenanceWindowLength), nil
	}
	start = time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())
	return start, start.Add(maintenanceWindowLength), nil
}

// isInMaintenanceWindow checks if the given time falls within the maintenance
// window: maintenanceWindowLength starting at the configured HH:MM.
func isInMaintenanceWindow(now time.Time, window string) bool {
	start, end, err := maintenanceWindowBounds(now, window)
	if err != nil {
		return false
	}
	return !now.Before(start) && now.Before(end)
}

// maintenanceWindowEnd returns when the window containing now closes. Only
// meaningful in-window.
func maintenanceWindowEnd(now time.Time, window string) time.Time {
	_, end, err := maintenanceWindowBounds(now, window)
	if err != nil {
		return now
	}
	return end
}

// deprecatedMaintenanceKeys names the retired scheduled_maintenance keys a
// daemon patrol config still sets. They are parsed and ignored.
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
	return keys
}

// shouldRunMaintenanceCycle reports whether a cycle is due: none has completed
// yet, or the last one is at least maintenanceCycleGap old.
func shouldRunMaintenanceCycle(now, lastRun time.Time) bool {
	return lastRun.IsZero() || now.Sub(lastRun) >= maintenanceCycleGap
}

// maintenanceCycleDeferred reports whether this tick leaves the nightly cycle
// to the update job. An update-triggered roll plans no maintenance step for a
// pod target, so in a pod the window starts the cycle itself; on a host the
// job does, and the window stands aside.
func maintenanceCycleDeferred(requested, triggerOn, pod bool) bool {
	return !requested && triggerOn && !pod
}

// runScheduledMaintenance serves the maintenance requests and runs the
// catch-ups a tick carries. A tick with no request starts no cycle, inside the
// configured window or out of it: the reconciler starts one when a duty is due
// (gt-usb54k), and such a tick runs only runUnrequestedTick. The stale-gc
// alerts are settled before that, in the window and out of it
// (maintenance_gc_stale.go); an archive-now request is served only after that
// check. A request file from the update job runs a cycle at any hour and is
// answered through its result file (maintenance_request.go). An archive-now
// request runs only the history archive pass and answers it
// (scheduled_maintenance_archive_request.go).
func (d *Daemon) runScheduledMaintenance() {
	pc := d.patrol()
	files := osRequestFiles{}
	dir := update.Dir(d.config.TownRoot)

	// The archive-now request runs the history archive pass and nothing else,
	// so a tick serving one returns before any window work. A malformed or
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

	// A request whose cycle already ran but whose result write failed is
	// answered from the remembered outcome, never rerun. An unreadable state
	// is answered failed for the same reason: neither may start a cycle.
	if requested && d.reanswerRememberedRequest(files, dir, request) {
		return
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

	// The external-server answer is read once per tick, here, and every branch
	// below takes this one answer: the gc gate, the backup's database list and
	// the catch-ups cannot disagree about where the Dolt server is.
	external, why := d.maintenance().gcExternal(d)
	// The tick's database list is taken at most once: the stale-gc check and the
	// gc cycle share it, so an external server is listed once per tick.
	list := sync.OnceValues(func() ([]string, error) { return d.backupDatabases(external) })

	// The stale-gc check rides every tick, in the window and out of it: the
	// failure it exists for is the window never opening at all, which an
	// in-window check would sleep through (gt-2l9zd). It reads the state file,
	// not the window, so it runs before the window is parsed.
	d.checkStaleMaintenanceGC(now, list)

	// The daily squash check rides every tick too, and keeps its own daily
	// gate: it reads the backup and Dolt numbers and is not tied to the window
	// or to the quiet-window guard, because a reading taken only in a quiet
	// instant would almost never be taken (gt-y6ovz). The block it is built
	// from decides whether any of it runs (maintenance_squash.go).
	d.triggerSquashCheck()

	// An archive-now request runs the history archive pass and nothing else,
	// and returns before any window work. It is reached only after the
	// stale-gc check above, so a tick that serves one still settles the
	// stale-gc alerts.
	if archiveRequested {
		d.serveArchiveRequest(archiveRequest)
		return
	}

	// The update job owns the nightly cycle when its trigger is on, except in
	// a pod, where the update plan runs no maintenance step and the cycle is
	// started by request. A B11 request is an instruction rather than this
	// tick's decision, so it still runs the cycle; the stale-gc check above
	// and the catch-ups below are the safety net and still run too.
	cycleDeferred := maintenanceCycleDeferred(requested, d.updateTriggerEnabled(), d.podMode)

	window := maintenanceWindow(pc)
	if window == "" && !requested {
		d.logger.Printf("scheduled_maintenance: no window configured, skipping")
		return
	}

	// Count a window that closed with gc still deferred (and escalate a
	// streak) before anything else, including outside the window. A requested
	// cycle with no window configured touches no window bookkeeping at all.
	if window != "" && !d.maintenanceGCRunning.Load() {
		d.closeDeferredGCWindow(now)
	}

	// A tick with no request starts no cycle, inside the configured window or
	// out of it: the reconciler starts one when a duty is due (gt-usb54k), and
	// the tick runs only the catch-ups. A request runs the cycle at any time of
	// day, so it skips the window and the gap since the last cycle.
	if !requested {
		d.runUnrequestedTick(now, external, window)
		return
	}

	// A gc cycle runs on its own goroutine; fold its completion time into
	// lastMaintenanceRun here, on the loop goroutine that owns the field.
	if finished := d.maintenanceGCFinishedAt.Swap(0); finished != 0 {
		if at := time.Unix(0, finished); at.After(d.lastMaintenanceRun) {
			d.lastMaintenanceRun = at
		}
	}

	if !requested && !shouldRunMaintenanceCycle(now, d.lastMaintenanceRun) {
		return // Already ran this window
	}

	// The update job asks for the nightly cycle through the maintenance
	// request, so a tick with no request starts nothing here.
	if cycleDeferred {
		return
	}

	// A standby (the town ESTOP or a Waned Ring) starts no gc, but the
	// night's backup still runs (startStandbyBackup). The window is consumed
	// only once that backup ends, so the gc waits for the catch-up. A request
	// is answered at once instead of being left to the job's timeout.
	reason := d.standbyReason(now)
	d.logStandby(&d.standbyMaintenance, "scheduled_maintenance", reason)
	if reason != "" {
		if requested {
			d.deferRequest(request, reason)
		}
		if window != "" {
			d.startStandbyBackup(window, "standby backup", external)
		}
		return
	}

	// A cycle that defers (town busy) leaves lastMaintenanceRun alone, so
	// the next 5-minute tick in the window retries. A request this tick cannot
	// serve because a cycle is already running is answered (maintenance_request.go)
	// rather than left to the job's timeout.
	if d.maintenanceGCRunning.Load() {
		if requested {
			d.answerBusyRequest(request)
		}
		return
	}
	// The Dolt server's data dir is on this host unless it is external: then it
	// is the pod's gt-dolt on the Mac (gt-lc16x3), and the gc still runs over
	// SQL — only the database list and "due" change source. The list is the
	// tick's own (list above), from the server (SHOW DATABASES, the backup's own
	// lister) or the data dir, and with no data dir here there is no old-gen
	// size to read, so the cycle's week alone decides and records no sizes.
	dataDir := d.maintenanceDataDir()
	localDataDir := !external
	if !localDataDir {
		d.logger.Printf("scheduled_maintenance: %s — listing the databases from the server; the gc runs over SQL, due weekly only", why)
	}
	databases, err := list()
	if err != nil || len(databases) == 0 {
		if !requested && external {
			// The server's list is the night's whole database set, backup
			// included: a failed or empty one fails the night and escalates,
			// as it did when the backup was the only work an external server
			// took (startStandbyBackup).
			d.maintenanceBackupFailed(externalDatabasesError(databases, err), "")
			return
		}
		d.logger.Printf("scheduled_maintenance: no databases discovered for %s (err=%v)", dataDir, err)
		if requested {
			detail := fmt.Sprintf("no databases discovered for %s", dataDir)
			if err != nil {
				detail = fmt.Sprintf("%s: %v", detail, err)
			}
			d.answerRequest(request, gcOutcomeFailed, detail)
		}
		return
	}
	where := fmt.Sprintf("in window %s", window)
	if requested {
		switch {
		case window == "":
			where = fmt.Sprintf("on the request for run %s (no window configured)", request.RunID)
		case !isInMaintenanceWindow(now, window):
			where = fmt.Sprintf("outside the window on the request for run %s", request.RunID)
		}
	}
	d.logger.Printf("scheduled_maintenance: %s, %d database(s) discovered", where, len(databases))
	if keys := deprecatedMaintenanceKeys(pc); len(keys) > 0 {
		d.logger.Printf("scheduled_maintenance: WARNING: deprecated config ignored — patrols.scheduled_maintenance.{%s} "+
			"have no effect; the schedule is weekly gc plus the old-gen trigger (gt-8z769.3)", strings.Join(keys, ","))
	}
	var requestedCycle *update.RequestFile
	if requested {
		requestedCycle = &request
	}
	// No window means no window end to record a deferral against; the cycle
	// still runs on the request.
	var windowEnd time.Time
	if window != "" {
		windowEnd = maintenanceWindowEnd(now, window)
	}
	d.startMaintenanceGC(databases, windowEnd, requestedCycle, localDataDir)
	if finished := d.maintenanceGCFinishedAt.Swap(0); finished != 0 {
		d.lastMaintenanceRun = time.Unix(0, finished)
	}
}

// runUnrequestedTick is the work of a tick that carries no request, inside the
// window or outside it: a missed backup (gt-wne04) and, for a database whose
// windows kept deferring, the gc that never ran (gt-uux5b). A database with
// nothing else to do is a silent skip (this fires every 5 minutes).
func (d *Daemon) runUnrequestedTick(now time.Time, external bool, window string) {
	// A malformed window also reads as "outside"; it must not enable
	// catch-ups and hide that the window (and its gc) never runs.
	if _, _, err := maintenanceWindowBounds(now, window); err == nil {
		d.maybeCatchUpBackup(now, external)
		// The gc's own freshness check still wants a backup, so a catch-up one
		// dispatched just above defers the gc to a later tick rather than
		// letting it run uncovered.
		d.maybeCatchUpGC(now, external)
	}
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
