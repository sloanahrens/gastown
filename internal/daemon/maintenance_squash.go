package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/beadsql"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doltbackup"
	"github.com/steveyegge/gastown/internal/doltsquash"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/lock"
	"github.com/steveyegge/gastown/internal/townstate"
)

// The rolling Dolt squash's daemon step (D9a and D9b-1 of
// docs/plans/2026-11-15-dolt-squash-plan.md; the design's "Trigger" and "The
// run").
//
// Once a day the check reads four numbers per database the squash block
// enables — the last nightly backup's size and duration, the round-trip p95 of
// the reads bd issues, and main's commit count — and doltsquash.Decide turns
// them into a decision the check logs. A database Decide finds due has its
// history archive run to the cut first, so the rebase never discards a commit
// no archive holds; an archive that cannot reach the cut within its budget
// leaves the run to the next day's check (squashArchiveToCut, gt-kq95uc). It is
// then run by doltsquash.Run, which holds the town's run marker for its whole
// length so two daemons cannot run it at once, the maintenance gc flag so a gc
// cycle cannot run beside it (gt-bufge0), and doltMaintMu's write side so no gc
// call or Dolt task runs beside it (gt-g0lds7). Each run is recorded in
// maintenance_state.json and in one daemon/squash_ledger.jsonl line (gt-5v1fye),
// and a failed run or a swap that kept both branches raises one attention item
// (gt-0g4yoa).
//
// The check rides the scheduled_maintenance tick but not its window and not
// its quiet-window guard: its readings are taken on every tick regardless, and
// a reading taken only in a quiet instant would almost never be taken
// (gt-y6ovz). It runs off the tick's goroutine because its Dolt reads and a
// run's steps can each wait out a bound and the loop carries the heartbeat
// (gt-uvxy, gt-23zbmi).

const (
	// squashCheckPatrol is the daily check's key in daemon/patrol_last_run.json.
	squashCheckPatrol = "squash_check"

	// squashCheckInterval is how often the check is due: the 24-hour gate a
	// run itself must pass (doltsquash.RunInterval), so the four numbers are
	// read once a day.
	squashCheckInterval = doltsquash.RunInterval

	// squashCheckRetryAfter is how soon a check that could not decide is due
	// again: re-reading every tick would repeat the same failure, and waiting
	// the whole day would leave it unseen for 24 hours.
	squashCheckRetryAfter = time.Hour

	// squashP95Rounds is how many round trips the query p95 is taken over, one
	// read per round, cycling the mix. Twenty is the floor gt-dc81 set for a
	// p95 to mean anything: a percentile over fewer samples is noise.
	squashP95Rounds = 20

	// squashP95Percent is the percentile the trigger compares.
	squashP95Percent = 95

	// squashP95Budget bounds the whole p95 series. A read that runs past it,
	// or fails, leaves the p95 unreadable rather than a smaller number.
	squashP95Budget = 20 * time.Second

	// squashDoltReadTimeout bounds one statement the check reads, as the
	// connection's read timeout.
	squashDoltReadTimeout = 10 * time.Second

	// squashLatencyProbeID is the id the mix's lookup asks for. No issue
	// carries it, so the lookup returns no row and still makes the full round
	// trip bd makes for an id it does not find.
	squashLatencyProbeID = "gt-squash-latency-probe"

	// squashRunMarkerFile is the run marker's name under <town>/daemon. One
	// run holds the flock on it for its whole length, so a second daemon's run
	// is refused before it sends a statement.
	squashRunMarkerFile = "squash_run.lock"

	// squashLedgerFile is the run ledger's name under <town>/daemon: one JSON
	// line per run, the per-run record the design keeps beside the state file.
	squashLedgerFile = "squash_ledger.jsonl"

	// squashRunBackupFreshness is how recent the last nightly backup must be
	// for a run to start: the 24 hours the design's step 1 allows, which is
	// also the age the restore path can use.
	squashRunBackupFreshness = 24 * time.Hour

	// squashStateAlertKey is the alert a state file the check cannot read
	// raises. One key for the condition, not one per database: `gt escalate`
	// records a repeat on the bead already open under the key, so a file that
	// stays unreadable leaves exactly one escalation behind.
	squashStateAlertKey = "squash:state"

	// squashStateResetAlertKey is the alert a held gate after a state reset
	// raises: a state write replaced an unreadable file, the squash records it
	// held are gone, and every database's gate is held for squashResetHold from
	// the stamp (gt-cbm58l).
	squashStateResetAlertKey = "squash:state-reset"

	// squashLastRunFutureAlertKeyPrefix names the alert a database whose last
	// recorded run is ahead of the check's clock raises. One key per database:
	// the fault is that database's record, so it must not merge with another
	// database's alert or with the town-wide state alert (gt-uia6nj).
	squashLastRunFutureAlertKeyPrefix = "squash:last-run-future:"
	// squashResetHold is how long the stamp holds every database's gate: the gate's own
	// interval, which squashCheckInterval follows too, so the two cannot drift apart.
	squashResetHold = doltsquash.RunInterval

	// squashAlertSource labels every item a run raises, as the state check's
	// alert does.
	squashAlertSource = "squash"
)

// squashMarkerPath is the run marker's file: <town>/daemon/squash_run.lock.
func squashMarkerPath(townRoot string) string {
	return filepath.Join(townRoot, "daemon", squashRunMarkerFile)
}

// How a run ended, in its state record and its ledger line, and the outcome of
// the check's own recovery line. A recovery's ledger line is not a run, so it
// writes no state record; a standing swap with no record takes
// squashOutcomeRecovered.
const (
	squashOutcomeCompleted = "completed"
	squashOutcomeFailed    = "failed"
	squashOutcomeRecovered = "recovered"
)

// errSquashMarkerUnavailable reports that the run marker could not be taken for
// a reason other than another holder: the flock could not be opened or locked,
// so the daemon cannot tell whether a run holds it. It is kept apart from
// doltsquash.ErrRunMarkerHeld because a lock failure is not evidence another
// run is in progress, and must not be read as one.
var errSquashMarkerUnavailable = errors.New("squash: the run marker cannot be taken")

// squashMarker is doltsquash.Marker over one flock file: Hold creates the file
// and takes the exclusive lock without waiting, so a run that finds it held is
// refused rather than queued, and Release gives it back. doltsquash.Run calls
// both, so the marker is held for the run's whole length and released on every
// way out.
type squashMarker struct {
	path    string
	release func()
}

// Hold takes the marker, or returns doltsquash.ErrRunMarkerHeld while another
// run holds it. A marker that could not be locked at all returns
// errSquashMarkerUnavailable, because that is not the same answer.
func (m *squashMarker) Hold() error {
	if m.release != nil {
		return fmt.Errorf("%w: this marker already holds it", errSquashMarkerUnavailable)
	}
	// The lock call creates the file but not its directory, and a fresh town
	// may not hold <town>/daemon yet.
	if err := os.MkdirAll(filepath.Dir(m.path), 0o755); err != nil {
		return fmt.Errorf("%w: %v", errSquashMarkerUnavailable, err)
	}
	release, ok, err := lock.FlockTryAcquire(m.path)
	if err != nil {
		return fmt.Errorf("%w: %v", errSquashMarkerUnavailable, err)
	}
	if !ok {
		return doltsquash.ErrRunMarkerHeld
	}
	m.release = release
	return nil
}

// Release gives the marker back. A marker that never held it releases nothing,
// so the deferred Release that follows a refused Hold is harmless.
func (m *squashMarker) Release() error {
	if m.release == nil {
		return nil
	}
	m.release()
	m.release = nil
	return nil
}

// squashLatencyMix is the read mix the check times: the three reads bd issues,
// as `gt dolt latency` runs them (internal/cmd/dolt_latency.go). Each statement
// passes beadsql's read-only guard before it is sent.
var squashLatencyMix = []beadsql.Query{
	beadsql.InProgressByAge(),
	beadsql.LabelPresent(squashLatencyProbeID, "latency"),
	beadsql.IssueCount(),
}

// squashStep is the daily check's built step: the settings for the databases
// the squash block enables. d.squashStep builds it, and only when the block is
// on; a nil step means the block is off, so there is no zero value to use.
type squashStep struct {
	settings *agentconfig.SquashSettings
}

// squashStep builds the daily check's step from the patrols config's squash
// block. It returns nil, with no error, when the block is absent or off: the
// daemon builds no squash step and its tick does nothing for it
// (config.ParseSquash). A block that is on but holds a value out of bounds is
// an error naming its daemon.json key, and no step is built, so the check never
// runs with a bound nobody wrote (gt-f1or4z).
func (d *Daemon) squashStep() (*squashStep, error) {
	var sm *agentconfig.ScheduledMaintenanceConfig
	if pc := d.patrol(); pc != nil && pc.Patrols != nil {
		sm = pc.Patrols.ScheduledMaintenance
	}
	settings, err := sm.ParseSquash()
	if err != nil {
		return nil, err
	}
	if settings == nil {
		return nil, nil
	}
	return &squashStep{settings: settings}, nil
}

// triggerSquashCheck runs the daily check when it is due, on its own
// goroutine. It is called on every scheduled_maintenance tick, so it decides
// due-ness itself rather than being called once a day: a daemon restart resets
// an in-process ticker but not the persisted last run (gt-ima2), and the
// check's own record is what keeps it to once a day.
//
// A step built from no block (the block absent or off) ends the tick here with
// nothing read and nothing logged. One check runs at a time: a tick that finds
// one in flight skips, so two checks cannot read the same numbers and record a
// second completion.
func (d *Daemon) triggerSquashCheck() {
	step, err := d.squashStep()
	if err != nil {
		d.logger.Printf("squash: WARNING: %v — the check did not run", err)
		return
	}
	if step == nil {
		return
	}
	now := d.maintenance().now()
	dec := evaluatePatrolDue(d.config.TownRoot, squashCheckPatrol, d.squashCheckRun.last(), now, squashCheckInterval)
	if !dec.due {
		// Silent: the tick reaches here every few minutes, and the due day's
		// readings line is the record of the check.
		return
	}
	if !d.squashCheckRunning.CompareAndSwap(false, true) {
		d.logger.Printf("squash: previous check still running — skipping this tick")
		return
	}
	if dec.warn != "" {
		d.logger.Printf("squash: WARNING: %s — %s", dec.warn, dec.note)
	} else {
		d.logger.Printf("squash: due — %s", dec.note)
	}
	d.maintenance().dispatch(func() {
		defer d.squashCheckRunning.Store(false)
		d.runSquashCheck(step, now)
	})
}

// runSquashCheck reads the four numbers for each enabled database, logs
// doltsquash.Decide's answer with the cut, and runs a due database through
// doltsquash.Run. A check that finished every database records its completion,
// so it is not due again for a day. A check that could not decide, could not
// recover or run, or found the run marker, the maintenance gc flag or
// doltMaintMu held is NOT recorded as completed: it is due again after
// squashCheckRetryAfter, so a day of unreadable inputs or a run a second
// daemon, a gc cycle or a Dolt task holds does not set the daily gate
// (overseer decision, gt-g4iwk0).
//
// A number that cannot be read is a WARNING naming it, and no verdict is
// logged for that database: a quiet-day line over an unreadable input would
// read a failed read as a clean day. The state file itself is the exception
// that fails closed: when it cannot be read no database is checked, one
// squash:state alert is raised, and the check is due again after
// squashCheckRetryAfter, so an unreadable file stops the step instead of
// reopening the gate it holds.
func (d *Daemon) runSquashCheck(step *squashStep, now time.Time) {
	undecided := false
	defer func() {
		at := d.maintenance().now()
		if undecided {
			// Backdated so the patrol's own interval makes it due again after
			// squashCheckRetryAfter rather than after the whole interval.
			at = at.Add(squashCheckRetryAfter - squashCheckInterval)
		}
		d.recordPatrolRun(&d.squashCheckRun, squashCheckPatrol, at)
	}()

	// Each database's 24-hour gate is its last recorded run, so a state file
	// that cannot be read leaves every database's gate unknown. It is not read
	// as "no run recorded": that would start a destructive run again on every
	// check the file stayed unreadable. The check decides for no database,
	// raises one squash:state alert, and is due again after the retry delay; a
	// later check that reads the file clears the alert.
	st, err := loadMaintenanceGCState(d.config.TownRoot)
	if err != nil {
		undecided = true
		d.logger.Printf("squash: WARNING: %v — the check ran no database: the run record's 24-hour gate cannot be read", err)
		d.escalateAlert(squashStateAlertKey, "squash", fmt.Sprintf(
			"the squash check cannot read %s, so it ran no database: the 24-hour gate is each database's last recorded run, and a run started without it could repeat on every check: %v",
			maintenanceGCStateFileName, err))
		return
	}
	// A replaced state file has lost the records the gate reads, so for a day
	// after the stamp every database counts as having run at the stamp, and one
	// alert says so. When the day ends each database reads its own record, and a
	// record lost in the reset is none: every database is due on the first check
	// past the day. Restoring the squash records from the kept copy before the day
	// ends is the operator's mitigation. The alert clears at the first check past
	// the day, which is up to one squash interval later. A stamp ahead of the
	// check's clock is a fault, never a hold to that date: the check decides for
	// no database and the fault alert replaces the reset alert.
	reset, held := st.StateResetAt, false
	if !reset.IsZero() {
		if reset.After(now.Add(time.Minute)) {
			undecided = true
			d.logger.Printf("squash: WARNING: the state reset stamp %s is in the future — the check ran no database", reset.UTC().Format(time.RFC3339))
			d.escalateAlert(squashStateAlertKey, "squash", fmt.Sprintf(
				"the squash check ran no database: %s holds a state reset stamp %s that is ahead of the clock, so the gate cannot be judged", maintenanceGCStateFileName, reset.UTC().Format(time.RFC3339)))
			d.clearAlerts("the squash state reset stamp is a fault, reported by squash:state", squashStateResetAlertKey)
			return
		}
		held = now.Sub(reset) < squashResetHold
	}
	d.clearAlerts("the squash check read the run record", squashStateAlertKey)
	if held {
		d.escalateAlert(squashStateResetAlertKey, "squash", fmt.Sprintf(
			"the squash gate was held after a state reset: %s was replaced at %s, and a hold runs %s from the stamp; its old bytes: %s",
			maintenanceGCStateFileName, reset.UTC().Format(time.RFC3339), squashResetHold, st.StateResetCopy))
	} else {
		d.clearAlerts("the squash state reset is more than a day old", squashStateResetAlertKey)
	}

	settings := doltsquash.Settings{
		Thresholds: doltsquash.Thresholds{
			BackupBytes:    step.settings.TriggerBackupBytes,
			BackupDuration: step.settings.TriggerBackupDuration,
			QueryP95:       step.settings.TriggerQueryP95,
		},
		KeepDays: step.settings.KeepDays,
	}
	// Each read carries its own bound, so the check needs no clock of its own
	// to cancel: a daemon shutdown does not have to cut a read short.
	ctx := context.Background()
	for _, db := range step.settings.Databases {
		// A failed or killed run can leave the database with no main, and its own
		// record then holds the 24-hour gate shut, so recovery runs first, before
		// the readings and Decide, whatever either says (gt-ngculo). A Recovery
		// that dropped or kept a branch is logged here (gt-6f9e8i); a held marker
		// and an error each leave this database's check undecided and skip it,
		// because its catalog is not one the readings and Decide can safely judge.
		recovery, err := d.maintenance().squashRecover(ctx, d, db, now, step.settings)
		if errors.Is(err, doltsquash.ErrRunMarkerHeld) {
			// A live run holds the town's marker, so the database's branches
			// belong to it: the recovery is skipped, and so is the rest of this
			// database's check, because the readings and Decide would only end
			// at the same marker. The check decided nothing, so it is due again
			// after the retry delay rather than held for a day.
			undecided = true
			d.logger.Printf("squash: %s: another daemon holds the run marker — skipping the recovery and this check", db)
			continue
		}
		if err != nil {
			// A recovery that failed may have left the dead run's branches in
			// place or only partly dropped, so the database's state is unknown:
			// Decide could start a run over an unrecovered catalog. The check is
			// due again after the retry delay rather than held for a day. The
			// failure raises the item a failed run raises, so an operator sees it.
			undecided = true
			d.logger.Printf("squash: WARNING: %s: the recovery failed: %v — the check did not decide", db, err)
			d.maintenance().escalate(d, squashAlertSource, squashRecoverErrorItem(db, err, squashLedgerPath(d.config.TownRoot)))
			continue
		}
		if recovery != nil {
			// The line names the recovery's work, so it is written only when a
			// branch was dropped or kept: a Recovery that changed no branch did
			// nothing for the line to report (gt-6f9e8i).
			if len(recovery.Dropped) > 0 || len(recovery.Kept) > 0 {
				d.logger.Printf("squash: %s: recovered a dead run (%s): dropped %s, kept %s: %s",
					db, recovery.State, squashBranchList(recovery.Dropped), squashBranchList(recovery.Kept), recovery.Reason)
			}
			// A recovery is visible the way a failed run is: one ledger line says
			// what it found and did. It is not a run: the line carries no time and
			// writes no run record, so the database's 24-hour gate stays its last
			// run's, or the swap stamp when it had none.
			if err := d.maintenance().squashLedger(d.config.TownRoot).append(newSquashRecoveryEntry(db, recovery)); err != nil {
				d.logger.Printf("squash: %s: WARNING: cannot write the ledger line to %s: %v", db, squashLedgerFile, err)
			}
			// A recovery that left a branch beside main, because a commit lives
			// only there, needs a person or the retention check: raise the item a
			// failed run raises. A complete recovery is settled, and one that only
			// dropped branches proved them safe, so neither raises one.
			if len(recovery.Kept) > 0 && !recovery.Complete() {
				d.maintenance().escalate(d, squashAlertSource, squashRecoveryItem(db, recovery, squashLedgerPath(d.config.TownRoot)))
			}
		}
		// A standing swap keeps its first stamp, or takes this check's clock when
		// it has none; a swap no longer standing clears its stamp.
		want := time.Time{}
		if recovery.Complete() {
			if want = st.Squash[db].SwappedAt; want.IsZero() {
				want = now
			}
		}
		if err := setSquashSwappedAt(d.config.TownRoot, db, want); err != nil {
			undecided = true
			d.logger.Printf("squash: %s: WARNING: cannot stamp the swap's time in %s: %v — the check did not decide", db, maintenanceGCStateFileName, err)
			continue
		}
		// A standing swap whose recorded time is at least settings.Retain old is
		// settled before the readings and Decide, which then run as today. A swap
		// first seen on this check has no recorded time yet, so it is younger than
		// the period. An error or a held guard keeps the time so the next check
		// tries again (gt-fuuwk0).
		if recovery.Complete() {
			if swappedAt := st.Squash[db].SwappedAt; !swappedAt.IsZero() && !now.Before(swappedAt.Add(step.settings.Retain)) {
				res, err := d.retainSquashDatabaseExclusive(ctx, db, now, swappedAt, step.settings)
				if err != nil {
					undecided = true
					d.logger.Printf("squash: WARNING: %s: the retention failed: %v — the check did not decide", db, err)
					// A held guard or marker only waits: the retention sent nothing, and
					// the next check tries again. An unreadable Job list is escalated, though it
					// matches errSquashGCRunning (gt-przrau). Any other error raises one item, as a
					// failed recovery does, so a person sees the failed retention (gt-rpzec6).
					if errors.Is(err, errSquashUpdateJobsUnreadable) || (!errors.Is(err, errSquashGCRunning) && !errors.Is(err, errSquashDoltTaskInFlight) && !errors.Is(err, doltsquash.ErrRunMarkerHeld)) {
						d.maintenance().escalate(d, squashAlertSource, squashRetainErrorItem(db, err))
					}
					continue
				}
				d.logger.Printf("squash: %s: retention: %s", db, res.Reason)
				// A verification that found a pair differing drops neither branch, so the
				// swap stands with both kept: one item names the pair (gt-rpzec6).
				if res.Mismatch != nil {
					d.maintenance().escalate(d, squashAlertSource, squashRetainMismatchItem(db, res.Mismatch))
				}
				if res.Dropped {
					if err := setSquashSwappedAt(d.config.TownRoot, db, time.Time{}); err != nil {
						undecided = true
						d.logger.Printf("squash: WARNING: %s: cannot clear the swap's time in %s: %v — the check did not decide", db, maintenanceGCStateFileName, err)
						continue
					}
				}
			}
		}
		readings := d.readSquashInputs(ctx, db, now)
		if names := readings.unreadable(); len(names) > 0 {
			undecided = true
			d.logger.Printf("squash: WARNING: %s: the check did not decide, unreadable: %s (%s)",
				db, strings.Join(names, ", "), readings.describe())
			continue
		}
		lastRun := st.Squash[db].LastRun
		if held && reset.After(lastRun) {
			lastRun = reset
			// A stamp up to a minute ahead of the clock is a hold, and Decide opens
			// the gate for a last run after now, so the stamp counts as now.
			if lastRun.After(now) {
				lastRun = now
			}
		}
		dec, err := doltsquash.Decide(now, lastRun, readings.inputs, settings)
		if err != nil {
			undecided = true
			d.logger.Printf("squash: WARNING: %s: %v — the check did not decide", db, err)
			// A last run ahead of the clock cannot be repaired by the next
			// check: the record the gate reads stays ahead for as long as it
			// stands, so the database stays undecided with only a warning line
			// to show for it. The alert names the database and no timestamp
			// value, so a standing record produces the same text every check.
			if errors.Is(err, doltsquash.ErrLastRunInFuture) {
				d.escalateAlert(squashLastRunFutureAlertKey(db), "squash", fmt.Sprintf(
					"the squash check cannot judge the gate of %s: its last run is recorded ahead of the clock", db))
			}
			continue
		}
		// Decide answered for this database, so a future-run alert raised for it
		// stands down on this check. A refusal of another kind (a keep window out
		// of bounds) did not judge the gate, so it leaves the alert open: the
		// record may still lie ahead of the clock (gt-pjfwt9).
		d.clearAlerts(fmt.Sprintf("the squash check judged the last run of %s", db), squashLastRunFutureAlertKey(db))
		reason := dec.Reason
		if !dec.Due {
			d.logger.Printf("squash: %s: %s (%s)", db, reason, readings.describe())
			continue
		}
		reason += ", cut " + dec.Cut.Format(time.RFC3339)
		d.logger.Printf("squash: %s: %s (%s)", db, reason, readings.describe())
		// A run starts only on a backup the restore path can use (design step
		// 1): an older one holds the run rather than squashing history the
		// backup does not cover.
		if readings.backupAge > squashRunBackupFreshness {
			undecided = true
			d.logger.Printf("squash: %s: holding: the last backup finished %v ago, and a run needs one within %v",
				db, readings.backupAge.Round(time.Minute), squashRunBackupFreshness)
			continue
		}
		// Design step 2: the history archive must cover the cut before the run
		// records its BEFORE (step 3), or the rebase discards commits that were
		// never written out. A run deferred here is not a failed decision: the
		// check records its completion, and the next day's check decides again
		// from the archive the deferral left further along (gt-kq95uc).
		archive, err := d.squashArchiveToCut(db, dec.Cut)
		switch {
		case errors.Is(err, errSquashArchiveScheduledPass):
			d.logger.Printf("squash: %s: the run waits for the next day's check: %s", db, err)
			continue
		case err != nil:
			d.logger.Printf("squash: %s: the run waits for the next day's check: the history archive did not reach the cut %s: %v",
				db, dec.Cut.UTC().Format(time.RFC3339), err)
			continue
		case !archive.Reached:
			d.logger.Printf("squash: %s: the run waits for the next day's check: the history archive is %s, short of the cut %s",
				db, archive.describe(), dec.Cut.UTC().Format(time.RFC3339))
			continue
		default:
			d.logger.Printf("squash: %s: %s", db, archive.covered(dec.Cut))
		}
		res, err := d.runSquashDatabaseExclusive(ctx, db, dec.Cut, step.settings)
		if errors.Is(err, errSquashGCRunning) {
			// The gc flag deferred this run: its stamp starts the deferral's day, and
			// the alert waits for that day (gt-2o03sg). A failure is logged and the
			// check is due again after squashCheckRetryAfter, so the next one asks again.
			undecided = true
			if err := d.markSquashDeferred(db); err != nil {
				d.logger.Printf("squash: WARNING: %s: %v — the deferral is not stamped, so the alert cannot count it", db, err)
				continue
			}
			d.logger.Printf("squash: %s: %v — the run waits for the next check, deferred since %s",
				db, err, d.squashDeferredSince(db).UTC().Format(time.RFC3339))
			if err := d.raiseSquashDeferAlert(db, now); err != nil {
				d.logger.Printf("squash: WARNING: %s: the deferral alert was not delivered: %v", db, err)
			}
			continue
		}
		// Any other outcome of the run ends the deferral (gt-2o03sg), clearing its
		// raised alert; a refused clear leaves the stamp standing, so the check is due again.
		if err := d.endSquashDeferral(db); err != nil {
			undecided = true
			d.logger.Printf("squash: WARNING: %s: %v", db, err)
		}
		switch {
		case errors.Is(err, errSquashDoltTaskInFlight):
			undecided = true
			d.logger.Printf("squash: %s: %v — the run waits for the next check", db, err)
		case errors.Is(err, doltsquash.ErrRunMarkerHeld):
			undecided = true
			d.logger.Printf("squash: %s: another daemon holds the run marker — skipping this check", db)
		case errors.Is(err, errSquashMarkerUnavailable):
			undecided = true
			d.logger.Printf("squash: WARNING: %s: %v — the run did not start", db, err)
		case err != nil:
			undecided = true
			d.logger.Printf("squash: WARNING: %s: the run failed: %v", db, err)
		case res.Held:
			d.logger.Printf("squash: %s: the run held: %s", db, res.Recovered.Reason)
		default:
			d.logger.Printf("squash: %s: the run finished", db)
		}
	}
}

// errSquashGCRunning reports that the maintenance gc flag is held, so the run
// did not start. The check is due again after squashCheckRetryAfter, not after
// the whole day. Each holder (the gc cycle, the catch-up backup and the archive
// pass) releases the flag by defer when its own run returns; how long that run
// takes is its own bound, and nothing here alarms a flag held for many retries.
var errSquashGCRunning = errors.New("the maintenance gc flag is held")

// errSquashUpdateJobsUnreadable reports an unreadable update Job list (gt-przrau).
var errSquashUpdateJobsUnreadable = errors.New("the update Jobs cannot be read")

// squashUpdateReadHold is holdSquashGuards' hold for an unreadable update Job list:
// it matches errSquashGCRunning and errSquashUpdateJobsUnreadable, and names no gc flag.
type squashUpdateReadHold struct{ reason string }

func (h squashUpdateReadHold) Error() string { return h.reason }

func (h squashUpdateReadHold) Is(target error) bool {
	return target == errSquashGCRunning || target == errSquashUpdateJobsUnreadable
}

// errSquashDoltTaskInFlight reports that doltMaintMu is still held after the
// wait bounded by maintenanceGCLockWait, so the run did not start.
var errSquashDoltTaskInFlight = errors.New("a daemon Dolt task or the gc holds the Dolt maintenance mutex")

// runSquashDatabaseExclusive runs one due database through runSquashDatabase
// while holdSquashGuards holds both guards, so no gc cycle or Dolt task runs
// beside the squash. A held guard returns its error and starts nothing.
func (d *Daemon) runSquashDatabaseExclusive(ctx context.Context, db string, cut time.Time, settings *agentconfig.SquashSettings) (doltsquash.RunResult, error) {
	var res doltsquash.RunResult
	err := d.holdSquashGuards("squash run of "+db, func() (err error) {
		res, err = d.runSquashDatabase(ctx, db, cut, settings)
		return err
	})
	return res, err
}

// holdSquashGuards runs fn while holding the maintenance gc flag and doltMaintMu's
// write side, so no gc cycle or Dolt task runs beside fn: the gc takes the side
// per database and Dolt tasks hold its read side through tryDoltTask. A held
// flag returns errSquashGCRunning and runs nothing; the mutex is waited for up
// to maintenanceGCLockWait, and one still held after it returns
// errSquashDoltTaskInFlight and runs nothing. The gc flag is taken before the
// wait and held through it; each guard is released by the take that ended, so a
// deferred run never frees a cycle's flag (gt-g0lds7). While it holds the flag it
// names itself in maintenanceFlagHolder (gt-w4xl61). Both guards are released on
// every return, a panic included.
//
// An update Job still active refuses before either guard is taken, with the
// reason updateRunHold names wrapped in errSquashGCRunning (gt-v7rrch); an
// unreadable Job list holds as squashUpdateReadHold (gt-przrau).
func (d *Daemon) holdSquashGuards(holder string, fn func() error) error {
	if reason, readFailed := d.updateRunHoldCause(d.maintenance().now()); reason != "" {
		if readFailed {
			return squashUpdateReadHold{reason: reason}
		}
		return fmt.Errorf("%s: %w", reason, errSquashGCRunning)
	}
	if !d.maintenanceGCRunning.CompareAndSwap(false, true) {
		return errSquashGCRunning
	}
	defer d.maintenanceGCRunning.Store(false)
	d.maintenanceFlagHolder.Store(holder)
	// The clear is a compare-and-swap so a name another holder set is never
	// erased. Defers run last-in first-out, so it runs before the release above.
	defer d.maintenanceFlagHolder.CompareAndSwap(holder, "")
	m := d.maintenance()
	if !d.lockWithin(m.now, m.sleep) {
		return errSquashDoltTaskInFlight
	}
	defer d.doltMaintMu.Unlock()
	return fn()
}

// runSquashDatabase runs the engine over one due database and records it. It
// opens one session and pins one connection to it, which MaxRuntime bounds both
// as the run's context and as the connection's read timeout: every statement
// runs on that session, so a dropped connection fails the run rather than
// letting a new session continue on main. doltsquash.Run holds the town's run
// marker for the run's whole length. A run refused by the marker has sent no
// statement: its error matches doltsquash.ErrRunMarkerHeld, and a marker that
// could not be taken matches errSquashMarkerUnavailable. Neither is a run, so
// neither writes a record.
func (d *Daemon) runSquashDatabase(ctx context.Context, db string, cut time.Time, settings *agentconfig.SquashSettings) (doltsquash.RunResult, error) {
	m := d.maintenance()
	conn, err := m.squashOpenDB(d.maintenanceDSN(db, settings.MaxRuntime))
	if err != nil {
		return doltsquash.RunResult{}, fmt.Errorf("squash: opening the connection to %s: %w", db, err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	runCtx, cancel := context.WithTimeout(ctx, settings.MaxRuntime)
	defer cancel()
	pin, err := conn.Conn(runCtx)
	if err != nil {
		return doltsquash.RunResult{}, fmt.Errorf("squash: taking a connection to %s: %w", db, err)
	}
	defer pin.Close()
	started := m.now()
	res, err := m.squashRun(runCtx, doltsquash.RunInput{
		Exec:    doltsquash.SQLExec{Conn: pin},
		Marker:  &squashMarker{path: squashMarkerPath(d.config.TownRoot)},
		Clock:   d.clk(),
		Sleeper: d.clk(),
		Cut:     cut,
	})
	finished := m.now()
	// A swap left standing with both branches kept for the retention check ran
	// no step, so it records no run: the next check says why in its log line
	// and only the retention check moves it.
	if res.Held || errors.Is(err, doltsquash.ErrRunMarkerHeld) || errors.Is(err, errSquashMarkerUnavailable) {
		return res, err
	}
	entry := newSquashLedgerEntry(db, started, finished, res, err)
	// The run is recorded whether or not it worked, so its day is not retried
	// run after run. A record that cannot be written is a WARNING, not a lost
	// run: the check's own patrol record still holds the next day.
	if err := recordSquashRun(d.config.TownRoot, db, started, entry.Outcome); err != nil {
		d.logger.Printf("squash: %s: WARNING: cannot record the run in %s: %v", db, maintenanceGCStateFileName, err)
	}
	if res.Swap.SwappedTip != "" {
		if err := setSquashSwappedAt(d.config.TownRoot, db, finished); err != nil {
			d.logger.Printf("squash: %s: WARNING: cannot stamp the swap's time in %s: %v", db, maintenanceGCStateFileName, err)
		}
	}
	if err := m.squashLedger(d.config.TownRoot).append(entry); err != nil {
		d.logger.Printf("squash: %s: WARNING: cannot write the ledger line to %s: %v", db, squashLedgerFile, err)
	}
	// A failed run leaves main in a state only a person or the recovery table
	// settles: raise one item naming what happened and where it leaves the
	// database. A completed run, a run the marker refused and a held run raise
	// nothing.
	switch entry.Outcome {
	case squashOutcomeFailed:
		m.escalate(d, squashAlertSource, squashRunItem(entry, res, squashLedgerPath(d.config.TownRoot)))
	}
	return res, err
}

// recoverSquashDatabase is the default recovery seam: it recovers a dead run's
// branches in one database through doltsquash.RecoverOnly, with the cut now
// minus keep_days as doltsquash.Decide computes it. It pins one session
// connection as runSquashDatabase does, so a dropped connection fails the
// recovery rather than letting a new session continue on main. The run marker is
// held for the recovery's length, so a live run's branches are not read as a
// dead run's.
func (d *Daemon) recoverSquashDatabase(ctx context.Context, db string, now time.Time, settings *agentconfig.SquashSettings) (*doltsquash.Recovery, error) {
	// No settings means no bound to run the recovery under: refuse before any
	// connection opens, rather than dereference the nil block.
	if settings == nil {
		return nil, fmt.Errorf("squash: recovering %s: no squash settings", db)
	}
	m := d.maintenance()
	conn, err := m.squashOpenDB(d.maintenanceDSN(db, settings.MaxRuntime))
	if err != nil {
		return nil, fmt.Errorf("squash: opening the connection to %s: %w", db, err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	runCtx, cancel := context.WithTimeout(ctx, settings.MaxRuntime)
	defer cancel()
	pin, err := conn.Conn(runCtx)
	if err != nil {
		return nil, fmt.Errorf("squash: taking a connection to %s: %w", db, err)
	}
	defer pin.Close()
	return doltsquash.RecoverOnly(runCtx, doltsquash.RecoverInput{
		Exec:   doltsquash.SQLExec{Conn: pin},
		Marker: &squashMarker{path: squashMarkerPath(d.config.TownRoot)},
		Cut:    now.Add(-time.Duration(settings.KeepDays) * 24 * time.Hour),
	})
}

// retainSquashDatabase is the default retention seam: it runs the second
// verification and retention on one database through doltsquash.RetainOnly with
// the run marker and settings.Retain, bounded by MaxRuntime. It pins one
// session connection as runSquashDatabase does, so a dropped connection fails
// the retention rather than letting a new session continue on main.
func (d *Daemon) retainSquashDatabase(ctx context.Context, db string, now, swappedAt time.Time, settings *agentconfig.SquashSettings) (doltsquash.RetainResult, error) {
	// No settings means no bound and no retain period: refuse before any
	// connection opens, rather than dereference the nil block.
	if settings == nil {
		return doltsquash.RetainResult{}, fmt.Errorf("squash: retaining %s: no squash settings", db)
	}
	m := d.maintenance()
	conn, err := m.squashOpenDB(d.maintenanceDSN(db, settings.MaxRuntime))
	if err != nil {
		return doltsquash.RetainResult{}, fmt.Errorf("squash: opening the connection to %s: %w", db, err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	runCtx, cancel := context.WithTimeout(ctx, settings.MaxRuntime)
	defer cancel()
	pin, err := conn.Conn(runCtx)
	if err != nil {
		return doltsquash.RetainResult{}, fmt.Errorf("squash: taking a connection to %s: %w", db, err)
	}
	defer pin.Close()
	return doltsquash.RetainOnly(runCtx, doltsquash.RetainInput{
		Exec:      doltsquash.SQLExec{Conn: pin},
		Marker:    &squashMarker{path: squashMarkerPath(d.config.TownRoot)},
		Now:       now,
		SwappedAt: swappedAt,
		Period:    settings.Retain,
	})
}

// retainSquashDatabaseExclusive runs the retention check on one database under
// the same two guards a squash run takes, since retention drops branches. A held
// guard returns the error a run returns and calls no seam.
func (d *Daemon) retainSquashDatabaseExclusive(ctx context.Context, db string, now, swappedAt time.Time, settings *agentconfig.SquashSettings) (doltsquash.RetainResult, error) {
	var res doltsquash.RetainResult
	err := d.holdSquashGuards("squash retention of "+db, func() (err error) {
		res, err = d.maintenance().squashRetain(ctx, d, db, now, swappedAt, settings)
		return err
	})
	return res, err
}

// squashArchiveCut is the history archive's answer for one database the check
// found due: the through-date its commit archive records, and whether that
// covers the run's cut.
type squashArchiveCut struct {
	// Through is the newest commit date the archive has written out, read from
	// the archive's own record in maintenance_state.json. It is the zero time
	// when nothing has been archived yet.
	Through time.Time
	// Reached reports that the archive covers the cut: its through-date is at
	// or after it, or the pass ran dry with the whole log written out.
	Reached bool
}

// describe renders the through-date for the check's log line.
func (c squashArchiveCut) describe() string {
	if c.Through.IsZero() {
		return "nothing archived yet"
	}
	return "through " + c.Through.UTC().Format(time.RFC3339)
}

// covered renders how a reached archive covers the cut for the check's log
// line. A through-date at or after the cut covers it on its own. One short of
// it covers it only because the pass ran dry, and the line says so rather than
// showing a date beside a cut it does not reach.
func (c squashArchiveCut) covered(cut time.Time) string {
	if c.Through.Before(cut) {
		return fmt.Sprintf("the history archive is %s, short of the cut %s, and its log has nothing more to write",
			c.describe(), cut.UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf("the history archive is %s, past the cut %s",
		c.describe(), cut.UTC().Format(time.RFC3339))
}

// errSquashArchiveScheduledPass reports that the check found the maintenance gc
// flag held, so the scheduled archive pass (or a maintenance cycle, or an
// archive request) is already running one. The check defers the run to the next
// day's check instead of running a second pass beside it.
var errSquashArchiveScheduledPass = errors.New("the scheduled archive pass is running")

// squashArchiveThrough reads one database's commit-archive through-date: the
// newest commit date its archive has written out, from the archive's own record
// in maintenance_state.json (ArchiveWatermark, scheduled_maintenance_archive.go).
// A missing record is the zero date — nothing archived yet — but an unreadable
// state file or a watermark that cannot bound a read is an error, never a date
// a later read could take for coverage: the run must not start on an archive
// position nobody can read.
func (d *Daemon) squashArchiveThrough(db string) (time.Time, error) {
	st, err := loadMaintenanceGCState(d.config.TownRoot)
	if err != nil {
		return time.Time{}, fmt.Errorf("reading the history archive's through-date for %s: %w", db, err)
	}
	wm := st.ArchiveWatermarks[db]
	if err := wm.Validate(); err != nil {
		return time.Time{}, fmt.Errorf("the history archive's through-date for %s: %w", db, err)
	}
	return wm.Date, nil
}

// squashArchiveToCut runs the design's step 2 for one due database (D10 of
// docs/plans/2026-11-15-dolt-squash-plan.md, gt-kq95uc): before the run records
// its BEFORE, the history archive has to cover the cut, because the rebase
// discards every commit at or before it.
//
// The through-date is the archive's own record, so a database already past the
// cut is not archived again: the pass runs only when the record is behind it.
// The pass is the scheduled_maintenance one (maintenanceArchive) with its own
// batch bounds and budget. It writes the same archive files and watermark the
// scheduled pass does, so it runs under the same maintenance gc flag: when the
// flag is already held, no pass runs and the run is deferred rather than
// duplicated beside the one in flight.
//
// The archive covers the cut when the re-read through-date is at or after it.
// It also covers it when the commit export ran dry: a short batch means the
// whole log is written out, so every commit the cut discards is archived even
// when the newest commit is older than the cut and the through-date can never
// reach it. A pass stopped short by its budget or its batch bound, or one that
// failed, returns Reached false — with the error when the failure is what kept
// it from covering the cut, so the check can name why. The caller leaves the
// run to the next day's check, which continues the pass from the watermark the
// stopped one recorded.
func (d *Daemon) squashArchiveToCut(db string, cut time.Time) (squashArchiveCut, error) {
	through, err := d.squashArchiveThrough(db)
	if err != nil {
		return squashArchiveCut{}, err
	}
	if !through.Before(cut) {
		return squashArchiveCut{Through: through, Reached: true}, nil
	}
	if !d.maintenanceGCRunning.CompareAndSwap(false, true) {
		return squashArchiveCut{}, errSquashArchiveScheduledPass
	}
	defer d.maintenanceGCRunning.Store(false)
	// The pass's unarchived set also speaks for the events export, which the
	// cut does not bear on: what the run waits for is the commit archive's
	// through-date, read from the record below.
	_, outcomes := d.maintenanceArchive([]string{db})
	return d.squashArchiveAfterPass(db, cut, outcomes)
}

// squashArchiveAfterPass reads the archive's through-date once the pass has run
// and says whether it covers the cut. A pass that reported no outcome for db is
// an error rather than "ran dry": archiveStopShort is the zero archiveStop, so
// an absent outcome read as one would start a run on an archive nobody
// reported on.
func (d *Daemon) squashArchiveAfterPass(db string, cut time.Time, outcomes map[string]archiveDatabaseOutcome) (squashArchiveCut, error) {
	export, ok := outcomes[db]
	if !ok {
		return squashArchiveCut{}, fmt.Errorf("the history archive reported no outcome for %s", db)
	}
	// Re-read the record rather than the export's own return: the through-date
	// is what the archive wrote down, and a pass that stopped part way may have
	// advanced it past the cut before it ran out.
	through, err := d.squashArchiveThrough(db)
	if err != nil {
		return squashArchiveCut{}, err
	}
	out := squashArchiveCut{Through: through}
	// The export's error is read before its stop: archiveStopShort is the zero
	// stop, so an outcome that carries an error and no stop would otherwise be
	// read as "the whole log was written out" and the run would start on an
	// archive nobody reported a working pass for. The through-date still covers
	// the cut on its own: it is the archive's own record of what was written.
	out.Reached = !through.Before(cut) ||
		(export.commits.err == nil && export.commits.stop == archiveStopShort)
	if !out.Reached && export.commits.err != nil {
		return out, fmt.Errorf("the history archive's commit export failed: %w", export.commits.err)
	}
	return out, nil
}

// squashRunRecord is, per database, the rolling squash's last run: the start
// the 24-hour gate compares, and how the run ended.
type squashRunRecord struct {
	LastRun time.Time `json:"last_run"`
	Outcome string    `json:"outcome"`
	// SwappedAt is when a standing swap was seen; zero when none stands.
	SwappedAt time.Time `json:"swapped_at,omitzero"`
}

// squashStateCorruptSuffix names the copy recordSquashRun keeps of a state
// file it cannot parse, beside the file itself.
const squashStateCorruptSuffix = ".corrupt"

// recordSquashRun records one run's start and outcome in maintenance_state.json.
// An absent file is written fresh and a parseable one is read, merged and
// written atomically. A file that cannot be read or parsed is never replaced:
// the run is not recorded, the file is left exactly as it is, and its bytes are
// kept once at maintenance_state.json.corrupt, which a later refusal leaves
// standing. The read and the write hold the state lock together.
func recordSquashRun(townRoot, db string, started time.Time, outcome string) error {
	maintenanceGCStateMu.Lock()
	defer maintenanceGCStateMu.Unlock()

	path := maintenanceGCStatePath(townRoot)
	st, err := readMaintenanceGCState(townRoot)
	if err != nil && !errors.Is(err, errMaintenanceGCStateAbsent) {
		return squashRecordRefusal(path, err)
	}
	rec := st.Squash[db]
	rec.LastRun, rec.Outcome = started, outcome
	st.Squash[db] = rec
	return atomicfile.EnsureDirAndWriteJSON(path, st)
}

// setSquashSwappedAt stamps db's swapped_at with at, or clears it when at is
// zero, under the state lock, and writes nothing when the value is unchanged. A
// record needs a last run to be read back, so a database with no record takes
// one with LastRun and SwappedAt at and Outcome squashOutcomeRecovered; the
// 24-hour gate counts from it, which changes nothing while the swap stands.
// Clearing with no record writes nothing.
func setSquashSwappedAt(townRoot, db string, at time.Time) error {
	maintenanceGCStateMu.Lock()
	defer maintenanceGCStateMu.Unlock()

	path := maintenanceGCStatePath(townRoot)
	st, err := readMaintenanceGCState(townRoot)
	if err != nil && !errors.Is(err, errMaintenanceGCStateAbsent) {
		return squashRecordRefusal(path, err)
	}
	rec, ok := st.Squash[db]
	if rec.SwappedAt.Equal(at) {
		return nil
	}
	if !ok {
		rec = squashRunRecord{LastRun: at.UTC(), Outcome: squashOutcomeRecovered}
	}
	rec.SwappedAt = at.UTC()
	st.Squash[db] = rec
	return atomicfile.EnsureDirAndWriteJSON(path, st)
}

// squashRecordRefusal keeps one copy of the state file recordSquashRun cannot
// read or parse and returns the refusal naming what happened to the copy. The
// original file is only read here, never written. A copy that already exists is
// the first refusal's and is left as it is.
func squashRecordRefusal(path string, stateErr error) error {
	refuse := func(note string) error {
		return fmt.Errorf("squash: %s is unreadable, so the run is not recorded and the file is left as it is (%v); %s",
			maintenanceGCStateFileName, stateErr, note)
	}
	copyPath, err := keepStateCopy(path)
	switch {
	case errors.Is(err, errStateCopyStands):
		return refuse(fmt.Sprintf("the copy kept at %s stands", copyPath))
	case err != nil:
		return refuse(err.Error())
	}
	return refuse(fmt.Sprintf("its bytes are kept at %s", copyPath))
}

// errStateCopyStands reports that the first copy of an unreadable state file is
// already there and is left as it is.
var errStateCopyStands = errors.New("the first copy stands")

// keepStateCopy keeps one copy of the state file at path+squashStateCorruptSuffix
// and returns its path. The copy is created exclusively, so the first one stands
// (errStateCopyStands) and a later corruption never overwrites it. The original
// is only read. Every other error names the copy's path and never the bytes.
func keepStateCopy(path string) (string, error) {
	return keepStateCopyWith(path, func(name string) (io.WriteCloser, error) {
		// 0600: the copy is evidence for the operator, and it must not be readable by
		// others beside a state file that was not (gt-wr0yww).
		return os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	})
}

// keepStateCopyWith is keepStateCopy over the function that creates the copy, so
// a test can fail the create, the write and the close.
func keepStateCopyWith(path string, create func(name string) (io.WriteCloser, error)) (string, error) {
	copyPath := path + squashStateCorruptSuffix
	data, err := os.ReadFile(path)
	if err != nil {
		return copyPath, fmt.Errorf("keeping a copy at %s failed: %v", copyPath, err)
	}
	f, err := create(copyPath)
	switch {
	case errors.Is(err, os.ErrExist):
		if fi, statErr := os.Lstat(copyPath); statErr == nil && !fi.Mode().IsRegular() {
			return copyPath, fmt.Errorf("keeping a copy at %s failed: something that is not a file is there", copyPath)
		}
		return copyPath, errStateCopyStands
	case err != nil:
		return copyPath, fmt.Errorf("keeping a copy at %s failed: %v", copyPath, err)
	}
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		os.Remove(copyPath)
		return copyPath, fmt.Errorf("writing the copy at %s failed: %v", copyPath, err)
	}
	return copyPath, nil
}

// squashLedgerEntry is one line in daemon/squash_ledger.jsonl: a run's record,
// or the check's own recovery line (Outcome squashOutcomeRecovered), which is
// not a run and so carries no time.
type squashLedgerEntry struct {
	DB string `json:"db"`
	// Started and Finished are the run's bounds. Both are zero on a recovery
	// line, which timed no run.
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished"`
	// Outcome is one of the squashOutcome constants.
	Outcome string `json:"outcome"`
	// CommitsBefore is main's commit count in the BEFORE record.
	CommitsBefore int64 `json:"commits_before"`
	// CommitsAfter is main's commit count after the swap. It is absent when the
	// run stopped before the swap: that zero is a missing reading, not a count.
	CommitsAfter *int64 `json:"commits_after,omitempty"`
	RebaseMs     int64  `json:"rebase_ms"`
	CatchupMs    int64  `json:"catchup_ms"`
	SwapMs       int64  `json:"swap_ms"`
	Tail         int    `json:"tail"`
	Retries      int    `json:"retries"`
	// Recovered is the recovery table's row: the one a run's start found when it
	// settled a dead run's branches before its first step, or the one the check's
	// own recovery line found.
	Recovered string `json:"recovered,omitempty"`
	// Dropped names the branches a recovery dropped, on a recovery line.
	Dropped []string `json:"dropped,omitempty"`
	// Kept names the branches a recovery left beside main, on a recovery line.
	Kept []string `json:"kept,omitempty"`
	// Reason is a recovery's log line: what it found and did, on a recovery line.
	Reason string `json:"reason,omitempty"`
	// Error is why a failed run stopped, with each credential-shaped word
	// replaced and the message cut to ledgerErrorLimit runes.
	Error string `json:"error,omitempty"`
	// ErrorClass is how the failed run ended: squashErrorClassTimeout,
	// squashErrorClassCanceled or squashErrorClassOther. It is absent when the
	// run had no error.
	ErrorClass string `json:"error_class,omitempty"`
}

// newSquashRecoveryEntry is the ledger line a recovery writes: the database, the
// row of the recovery table it found, and the branches it dropped or kept. A
// recovery is not a run, so the line carries no time and writes no run record.
func newSquashRecoveryEntry(db string, r *doltsquash.Recovery) squashLedgerEntry {
	return squashLedgerEntry{
		DB:        db,
		Outcome:   squashOutcomeRecovered,
		Recovered: string(r.State),
		Dropped:   r.Dropped,
		Kept:      r.Kept,
		Reason:    r.Reason,
	}
}

// newSquashLedgerEntry is what one run's record holds. The run's error is kept
// in the entry rather than re-derived from the result: a step that fails
// returns the result it reached, and the error says which step stopped it.
func newSquashLedgerEntry(db string, started, finished time.Time, res doltsquash.RunResult, runErr error) squashLedgerEntry {
	e := squashLedgerEntry{
		DB:            db,
		Started:       started,
		Finished:      finished,
		CommitsBefore: res.Summary.CommitsBefore,
		RebaseMs:      res.Summary.Rebase.Milliseconds(),
		CatchupMs:     res.Summary.Catchup.Milliseconds(),
		SwapMs:        res.Summary.Swap.Milliseconds(),
		Tail:          res.Summary.Tail,
		Retries:       res.Summary.Retries,
	}
	if res.Summary.AfterRead {
		after := res.Summary.CommitsAfter
		e.CommitsAfter = &after
	}
	if res.Recovered != nil {
		e.Recovered = string(res.Recovered.State)
	}
	switch {
	case runErr != nil:
		e.Outcome, e.Error = squashOutcomeFailed, redactLedgerError(runErr.Error())
		e.ErrorClass = squashErrorClass(runErr)
	default:
		e.Outcome = squashOutcomeCompleted
	}
	return e
}

// ledgerErrorLimit is the longest run error a ledger line carries, in runes,
// counting the "..." a cut adds. The nightly backup archives the ledger.
const ledgerErrorLimit = 256

// ledgerRedactedMarker replaces a word of a run error that could hold a
// credential.
const ledgerRedactedMarker = "<redacted>"

// squashErrorClass names, in the ledger's error_class, how a failed run ended:
// the classes a reader tells apart without parsing the message.
const (
	squashErrorClassTimeout  = "timeout"
	squashErrorClassCanceled = "canceled"
	squashErrorClassOther    = "other"
)

// squashErrorClass is the ledger's error_class for runErr: timeout for a run
// that hit its deadline, canceled for one whose context was canceled, and other
// for every other error.
func squashErrorClass(runErr error) string {
	switch {
	case errors.Is(runErr, context.DeadlineExceeded):
		return squashErrorClassTimeout
	case errors.Is(runErr, context.Canceled):
		return squashErrorClassCanceled
	default:
		return squashErrorClassOther
	}
}

// redactLedgerError is what the ledger records for a failed run's error. The
// message first passes through land.ScrubText, the town's content rule, which
// finds a token glued to other characters or embedded in a path; the word pass
// below finds a token only at the start of a word. It is then split into words
// and each word is replaced with
// ledgerRedactedMarker when it could hold a credential: it contains an @ or a
// ://, townstate.FindCredentials flags it (a NAME=value pair), or
// config.LooksLikeSecret finds a token in it. A Dolt or driver error that
// quotes the connection string back therefore reaches neither the ledger nor
// the nightly backup that archives it. The result is cut to ledgerErrorLimit
// runes, ending in "..." when the message was longer.
func redactLedgerError(msg string) string {
	msg = land.ScrubText(msg)
	words := strings.Fields(msg)
	for i, word := range words {
		if strings.Contains(word, "@") || strings.Contains(word, "://") ||
			len(townstate.FindCredentials([]byte(word))) > 0 ||
			agentconfig.LooksLikeSecret("", word) {
			words[i] = ledgerRedactedMarker
		}
	}
	out := strings.Join(words, " ")
	if r := []rune(out); len(r) > ledgerErrorLimit {
		out = string(r[:ledgerErrorLimit-3]) + "..."
	}
	return out
}

// squashRunItem is the item a failed run raises. Its first line names the
// database and what happened, because that line becomes the escalation's
// title, whose source is already "squash" (so the line does not say it again);
// the body carries what stopped the run (its error), the run's times, where
// its ledger line is, and the state the recovery table leaves the database in.
func squashRunItem(e squashLedgerEntry, res doltsquash.RunResult, ledgerPath string) string {
	what := "the run failed: " + e.Error
	return fmt.Sprintf("%s: %s\nThe run started %s and finished %s; one line per run is in %s.\n%s",
		e.DB, what, e.Started.UTC().Format(time.RFC3339), e.Finished.UTC().Format(time.RFC3339),
		ledgerPath, squashRunState(res))
}

// squashRecoveryItem is the item a recovery that kept a branch raises. Like
// squashRunItem its first line opens at the database, and the state the
// recovery found follows it; the body names the branches it kept and dropped,
// its reason, and where its ledger line is.
func squashRecoveryItem(db string, r *doltsquash.Recovery, ledgerPath string) string {
	return fmt.Sprintf("%s: the recovery kept a branch: %s\nThe recovery kept %s and dropped %s; its line is in %s.\n%s",
		db, r.State, squashBranchList(r.Kept), squashBranchList(r.Dropped), ledgerPath, r.Reason)
}

// squashRecoverErrorItem is the item a recovery that failed raises. Like the
// other squash items its first line opens at the database, because the
// escalation's title already names the source. The body carries the error,
// redacted as the ledger's errors are, and where the ledger is: the check did
// not decide this database, so the next check decides it again.
func squashRecoverErrorItem(db string, err error, ledgerPath string) string {
	return fmt.Sprintf("%s: the recovery failed: %s\nThe check did not decide; its ledger is in %s.",
		db, redactLedgerError(err.Error()), ledgerPath)
}

// squashRetainMismatchItem is the item a retention check raises when its second
// verification found a commit pair whose tables differ. Its first line opens at
// the database and names the pair. It carries no time, so a standing mismatch
// repeats the same text on every check.
func squashRetainMismatchItem(db string, m *doltsquash.RetentionMismatch) string {
	return fmt.Sprintf("%s: the retention check kept both branches: %s\nThe check dropped neither main-pre-squash nor compact-base; the next check verifies again.",
		db, m.String())
}

// squashRetainErrorItem is the item a retention check that failed raises. Its
// error is redacted as squashRecoverErrorItem redacts it, and it carries no
// time, so a standing failure repeats the same text.
func squashRetainErrorItem(db string, err error) string {
	return fmt.Sprintf("%s: the retention failed: %s\nThe check did not decide; the next check tries the retention again.",
		db, redactLedgerError(err.Error()))
}

// squashRunState renders, in the design's recovery-table terms ("Recovery by
// state"), what the run left the database holding: the row a start's recovery
// applied when it found a dead run, and where main and the work branches stand
// after the run stopped. That is what decides the next check's step, so it is
// what the item says.
func squashRunState(res doltsquash.RunResult) string {
	var parts []string
	if res.Recovered != nil {
		parts = append(parts, fmt.Sprintf("the start found the database in the row %q and recovered it: %s",
			res.Recovered.State, res.Recovered.Reason))
	}
	switch {
	case res.Swap.SwappedTip != "":
		parts = append(parts, "the run stopped in or after the swap, which moves main in place; the next check settles the work branches")
	case res.Before.Tip != "":
		parts = append(parts, "the run stopped before the swap, so main was never renamed; the next check drops compact-work and compact-base by state")
	case res.Recovered != nil:
		parts = append(parts, "the run stopped after its start's recovery and ran no step of its own, so the database is in the state the recovery left it")
	default:
		parts = append(parts, "no recovery row was applied and no step ran, so the database is as the check found it")
	}
	return strings.Join(parts, "; ") + "."
}

// squashLedger is the run ledger's file and the operations one line takes. The
// operations are fields so a test can fail one: a record that does not
// marshal, an unmakeable directory and a failed write cannot be arranged on the
// town's own filesystem.
type squashLedger struct {
	path    string
	marshal func(v any) ([]byte, error)
	mkdir   func(path string, perm os.FileMode) error
	open    func(path string, flag int, perm os.FileMode) (*os.File, error)
	write   func(f *os.File, b []byte) (int, error)
}

// squashLedgerPath is the run ledger's file: <town>/daemon/squash_ledger.jsonl.
func squashLedgerPath(townRoot string) string {
	return filepath.Join(townRoot, "daemon", squashLedgerFile)
}

// newSquashLedger is the ledger at its town path, reading and writing for real.
func newSquashLedger(townRoot string) squashLedger {
	return squashLedger{
		path:    squashLedgerPath(townRoot),
		marshal: json.Marshal,
		mkdir:   os.MkdirAll,
		open:    os.OpenFile,
		write:   (*os.File).Write,
	}
}

// append writes one run's line as a single append write, so a line never
// interleaves a line another run wrote beside it.
func (l squashLedger) append(e squashLedgerEntry) error {
	line, err := l.marshal(e)
	if err != nil {
		return err
	}
	if err := l.mkdir(filepath.Dir(l.path), 0o755); err != nil {
		return err
	}
	f, err := l.open(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := l.write(f, append(line, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// squashReadings is what the daily check read for one database: the three
// trigger inputs, the commit count the design logs as the size trigger's proxy,
// and the last backup's age, which the run's first step requires before it
// starts.
type squashReadings struct {
	inputs       doltsquash.Inputs
	commits      int64
	commitsErr   error
	backupAge    time.Duration
	backupAgeErr error
}

// readSquashInputs reads one database's numbers. A number that cannot be read
// is a Failed reading or a recorded error, never a zero: doltsquash.Decide
// names an unreadable input and compares nothing, so an unreadable trigger
// cannot trip a run. db is a name config.ParseSquash accepted, so it holds only
// letters, digits, underscore and hyphen before it reaches the DSN.
func (d *Daemon) readSquashInputs(ctx context.Context, db string, now time.Time) squashReadings {
	var r squashReadings
	r.inputs.BackupBytes, r.inputs.BackupDuration, r.backupAge, r.backupAgeErr = d.readSquashBackup(db, now)

	conn, err := d.maintenance().squashOpenDB(d.maintenanceDSN(db, squashDoltReadTimeout))
	if err != nil {
		err = fmt.Errorf("squash: opening the connection to %s: %w", db, err)
		r.inputs.QueryP95 = doltsquash.Failed[time.Duration](err)
		r.commitsErr = err
		return r
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	ex := doltsquash.SQLExec{Conn: conn}

	r.inputs.QueryP95 = squashQueryP95(ctx, ex, d.maintenance().now)

	countCtx, cancel := context.WithTimeout(ctx, squashDoltReadTimeout)
	defer cancel()
	r.commits, r.commitsErr = squashMainCommits(countCtx, ex)
	return r
}

// readSquashBackup reads the newest complete backup that holds db: its size,
// the night's duration, and its age. The manifest records one duration per
// night, not per database, so every database backed up that night reports the
// same duration.
func (d *Daemon) readSquashBackup(db string, now time.Time) (size doltsquash.Reading[int64], duration doltsquash.Reading[time.Duration], age time.Duration, ageErr error) {
	root, err := d.maintenance().backupRoot()
	if err != nil {
		err = fmt.Errorf("squash: the backup root: %w", err)
		return doltsquash.Failed[int64](err), doltsquash.Failed[time.Duration](err), 0, err
	}
	b, ok, err := doltbackup.LastFor(root, db)
	if err != nil {
		err = fmt.Errorf("squash: reading the backups under %s: %w", root, err)
		return doltsquash.Failed[int64](err), doltsquash.Failed[time.Duration](err), 0, err
	}
	if !ok {
		err = fmt.Errorf("squash: no complete backup holds %s", db)
		return doltsquash.Failed[int64](err), doltsquash.Failed[time.Duration](err), 0, err
	}
	// dirSize is the size the gc reasons about: the database's regular files
	// with Dolt's journal left out.
	bytes, err := dirSize(filepath.Join(b.Path, db))
	if err != nil {
		size = doltsquash.Failed[int64](fmt.Errorf("squash: measuring the backup of %s: %w", db, err))
	} else {
		size = doltsquash.Read(bytes)
	}
	started, finished := b.Manifest.Started, b.Manifest.Finished
	if started.IsZero() || finished.IsZero() || finished.Before(started) {
		bad := fmt.Errorf("squash: the backup of %s records started %v and finished %v, so its duration cannot be read",
			db, started, finished)
		return size, doltsquash.Failed[time.Duration](bad), 0, bad
	}
	duration = doltsquash.Read(finished.Sub(started))
	return size, duration, now.Sub(finished), nil
}

// unreadable names the numbers the check could not read, in the order the log
// line gives them. An empty result means every number was read.
func (r squashReadings) unreadable() []string {
	var names []string
	if r.inputs.BackupBytes.Err != nil {
		names = append(names, "backup bytes")
	}
	if r.inputs.BackupDuration.Err != nil {
		names = append(names, "backup duration")
	}
	if r.inputs.QueryP95.Err != nil {
		names = append(names, "query p95")
	}
	if r.commitsErr != nil {
		names = append(names, "main commits")
	}
	return names
}

// describe renders the readings for the check's log line.
func (r squashReadings) describe() string {
	var backup string
	switch {
	case r.inputs.BackupBytes.Err != nil:
		backup = "backup unreadable: " + r.inputs.BackupBytes.Err.Error()
	case r.inputs.BackupDuration.Err != nil:
		backup = fmt.Sprintf("backup %s, duration unreadable: %v", formatBytes(r.inputs.BackupBytes.Value), r.inputs.BackupDuration.Err)
	default:
		backup = fmt.Sprintf("backup %s in %v", formatBytes(r.inputs.BackupBytes.Value), r.inputs.BackupDuration.Value.Round(time.Millisecond))
		if r.backupAgeErr == nil {
			backup += fmt.Sprintf(", %v old", r.backupAge.Round(time.Minute))
		}
	}
	p95 := "query p95 unreadable"
	if r.inputs.QueryP95.Err != nil {
		p95 += ": " + r.inputs.QueryP95.Err.Error()
	} else {
		p95 = fmt.Sprintf("query p95 %v", r.inputs.QueryP95.Value.Round(time.Microsecond))
	}
	commits := "main commits unreadable"
	if r.commitsErr != nil {
		commits += ": " + r.commitsErr.Error()
	} else {
		commits = fmt.Sprintf("main commits %d", r.commits)
	}
	return backup + "; " + p95 + "; " + commits
}

// squashMainCommitsSQL is main's commit count, the fourth number the design's
// check reads. It is the statement the engine reads the count with after a
// swap (doltsquash.Run's mainCommits).
const squashMainCommitsSQL = "SELECT COUNT(*) FROM dolt_log('main')"

// squashMainCommits reads main's commit count through ex.
func squashMainCommits(ctx context.Context, ex doltsquash.Exec) (int64, error) {
	rows, err := ex.Exec(ctx, squashMainCommitsSQL)
	if err != nil {
		return 0, err
	}
	if len(rows.Data) != 1 || len(rows.Data[0]) != 1 {
		return 0, fmt.Errorf("squash: the commit count of main returned %d records holding %d values in the first, want one value",
			len(rows.Data), firstRecordValues(rows.Data))
	}
	n, err := strconv.ParseInt(rows.Data[0][0], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("squash: the commit count of main read %q, want a number", rows.Data[0][0])
	}
	return n, nil
}

// firstRecordValues is how many values the first record holds, 0 when there is
// no record.
func firstRecordValues(data [][]string) int {
	if len(data) == 0 {
		return 0
	}
	return len(data[0])
}

// squashQueryP95 times the reads bd issues against ex and returns their
// nearest-rank 95th percentile. One read runs per round, cycling the mix; the
// budget bounds the whole series. A read that fails, or a budget that runs out,
// leaves the p95 unreadable rather than a number taken from fewer, faster
// reads.
func squashQueryP95(ctx context.Context, ex doltsquash.Exec, now func() time.Time) doltsquash.Reading[time.Duration] {
	budget, cancel := context.WithTimeout(ctx, squashP95Budget)
	defer cancel()

	statements := make([]string, len(squashLatencyMix))
	for i, q := range squashLatencyMix {
		statement, err := q.Inline()
		if err != nil {
			return doltsquash.Failed[time.Duration](fmt.Errorf("squash: the latency mix's read %d: %w", i, err))
		}
		statements[i] = statement
	}
	samples := make([]time.Duration, 0, squashP95Rounds)
	for i := 0; i < squashP95Rounds; i++ {
		start := now()
		if _, err := ex.Exec(budget, statements[i%len(statements)]); err != nil {
			return doltsquash.Failed[time.Duration](fmt.Errorf(
				"squash: latency read %d of %d: %w", i+1, squashP95Rounds, err))
		}
		samples = append(samples, now().Sub(start))
	}
	return doltsquash.Read(squashP95(samples))
}

// squashP95 returns the nearest-rank squashP95Percent percentile of samples:
// the sample at rank ceil(squashP95Percent*N/100), counting from one. The rank
// is integer arithmetic, so float rounding never moves it by one sample.
// samples must not be empty; squashQueryP95 records one per round and only asks
// once it holds them all.
func squashP95(samples []time.Duration) time.Duration {
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	rank := (squashP95Percent*len(sorted) + 99) / 100
	return sorted[rank-1]
}

// squashBranchList names the branches of a recovery for its log line, or "none".
func squashBranchList(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// alertClockPath is the alert clock's directory for the daemon's squash
// deferral stamps: <town>/daemon/alert_clock, beside the daemon's other state
// files (gt-b8na21).
func alertClockPath(townRoot string) string {
	return filepath.Join(townRoot, "daemon", "alert_clock")
}

// squashDeferClockKey is the alert clock key holding when the gc flag first
// deferred db's squash checks: one entry per database (gt-b8na21).
func squashDeferClockKey(db string) string {
	return "squash-defer:" + db
}

// squashDeferredSince returns when the gc flag first deferred db's squash
// checks, read from the stamp the alert clock persists under
// squashDeferClockKey. A database with no stamp, an entry that cannot be read
// and an entry that is not a timestamp all read as the zero time, so the
// caller treats the database as not yet deferred. The clock sits under the
// town root, so the stamp survives the daemon's rolls. markSquashDeferred is
// its write.
func (d *Daemon) squashDeferredSince(db string) time.Time {
	at, _ := alertClock{dir: alertClockPath(d.config.TownRoot)}.last(squashDeferClockKey(db))
	return at
}

// markSquashDeferred stamps when the gc flag first deferred db's squash checks
// on the alert clock, under squashDeferClockKey. A database already stamped
// keeps its time, so the alert's day counts from the start of the run rather
// than from the latest deferral, and a daemon roll does not restart it. A stamp
// that cannot be written is returned, because a lost stamp hides the run from
// the alert (gt-n6kgco).
func (d *Daemon) markSquashDeferred(db string) error {
	if !d.squashDeferredSince(db).IsZero() {
		return nil
	}
	if err := (alertClock{dir: alertClockPath(d.config.TownRoot)}).stamp(squashDeferClockKey(db), d.clk().Now()); err != nil {
		return fmt.Errorf("marking the squash deferral of %q: %w", db, err)
	}
	return nil
}

// clearSquashDeferred removes db's persisted deferral stamp and its squash-alerted
// mark, so its next deferral starts a new run rather than continuing the one the
// stamp began, and that run is alerted afresh rather than suppressed by the mark
// the old run left. The mark goes first: if it cannot be removed the stamp stays,
// so the run is not reset while its mark outlives it, and the error is returned.
// A database with no stamp or mark is already clear, so its removal reports no
// error; any other failure is returned, because a stamp that outlives the run it
// started would keep that run's window alive (gt-jykwan, gt-w9z5ob).
func (d *Daemon) clearSquashDeferred(db string) error {
	dir := alertClockPath(d.config.TownRoot)
	for _, key := range []string{squashAlertedClockKey(db), squashDeferClockKey(db)} {
		err := os.Remove(filepath.Join(dir, key))
		if err == nil || errors.Is(err, os.ErrNotExist) {
			continue
		}
		return fmt.Errorf("clearing the squash deferral entry %q for %q: %w", key, db, err)
	}
	return nil
}

// endSquashDeferral ends db's squash deferral: a database whose alerted mark
// reads as set sends one clear of its alert, so a run that ends closes it before
// its next deferral starts. clearSquashDeferred then removes the deferral stamp
// and the mark. A refused clear names db, leaves both standing and is tried
// again by the next end (gt-4ji3nf).
func (d *Daemon) endSquashDeferral(db string) error {
	clock := alertClock{dir: alertClockPath(d.config.TownRoot)}
	if _, alerted := clock.last(squashAlertedClockKey(db)); alerted {
		if err := d.clearAlertsErr("the squash deferral ended", "squash:gc-flag-held:"+db); err != nil {
			return fmt.Errorf("ending the squash deferral of %q: %w", db, err)
		}
	}
	return d.clearSquashDeferred(db)
}

// squashDeferAlertAfter is how long the gc flag may defer a database's squash
// checks before the alert is raised: a day. The two holders of the flag release
// it by deferring and run far shorter than a day, so a day of deferrals means
// the squash is stalled. The alert clock is meant to be the persisted since-stamp
// of gt-b8na21, not process uptime, so a daemon roll does not reset it.
const squashDeferAlertAfter = 24 * time.Hour

// squashDeferAlertDueSince reports whether the deferral alert is due for a
// database whose consecutive gc-flag deferrals began at first, at time now,
// given whether that database has already been alerted. A zero first (no
// deferral yet) and an alerted database are never due; otherwise the alert
// waits squashDeferAlertAfter from first. Both times are passed in, never read,
// so the decision is pure and its test needs no clock.
func squashDeferAlertDueSince(first, now time.Time, alerted bool) bool {
	if alerted || first.IsZero() {
		return false
	}
	return now.Sub(first) >= squashDeferAlertAfter
}

// squashDeferAlertMessage is the one-line alert for db, whose squash checks the
// gc flag has deferred for held. It names the database and the whole hours held
// and no other value. A control or line-separator rune in db prints as '?', so
// the message stays one line.
func squashDeferAlertMessage(db string, held time.Duration) string {
	db = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return '?'
		}
		return r
	}, db)
	return fmt.Sprintf("squash: %s deferred by the gc flag for %dh", db, int(held/time.Hour))
}

// squashAlertedClockKey is the alert clock key marking db's squash deferral
// alert as raised: one entry per database (gt-jyjnxd). db is a name
// config.ParseSquash accepted, so it holds only letters, digits, underscore and
// hyphen before it reaches this entry's path.
func squashAlertedClockKey(db string) string {
	return "squash-alerted:" + db
}

// squashLastRunFutureAlertKey is the alert key for db's recorded last run
// lying ahead of the check's clock. db is a name config.ParseSquash accepted,
// so it holds only letters, digits, underscore and hyphen before it reaches
// this key (gt-uia6nj).
func squashLastRunFutureAlertKey(db string) string {
	return squashLastRunFutureAlertKeyPrefix + db
}

// raiseSquashDeferAlert raises the deferral alert for db when the gc flag has
// held its squash checks for squashDeferAlertAfter, and returns the delivery
// error when it does. A database with no deferral stamp, one deferred for less
// than a day and one already marked alerted raise nothing. The stamp is read
// from the alert clock, so a daemon roll does not restart the wait (gt-b8na21).
//
// A delivered alert is marked under squashAlertedClockKey, and the mark is read
// back here, so a marked database raises no second alert however often the
// deferral asks (gt-w9z5ob). A mark that cannot be read or parsed reads as not
// alerted, so once the day is up the alert is raised again and the mark
// rewritten: the clock's contract puts one extra alert ahead of hiding the
// condition (alert_clock.go).
// A failed delivery, and a mark that cannot be written, return their error and
// leave no mark, so the next deferral asks again (gt-7z081y) rather than losing
// the alert. runSquashCheck's gc-flag deferral is the caller (gt-2o03sg).
func (d *Daemon) raiseSquashDeferAlert(db string, now time.Time) error {
	clock := alertClock{dir: alertClockPath(d.config.TownRoot)}
	first := d.squashDeferredSince(db)
	_, alerted := clock.last(squashAlertedClockKey(db))
	if !squashDeferAlertDueSince(first, now, alerted) {
		return nil
	}
	if err := d.escalateAlertErr("squash:gc-flag-held:"+db, "squash", squashDeferAlertMessage(db, now.Sub(first))); err != nil {
		return err
	}
	return clock.stamp(squashAlertedClockKey(db), now)
}
