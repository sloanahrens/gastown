package jobs

import (
	"errors"
	"io/fs"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// dutyPrefix names each duty row's job; the reconciler's duty name follows it.
const dutyPrefix = "duty:"

// dutyRecordRow names the row for a duty state record that exists but cannot be
// read: no duty's verdict survives, so one row says so.
const dutyRecordRow = dutyPrefix + "record"

// patrolConfigRow names the row for a patrol config the daemon cannot decode:
// no step reads its on or off state from it, so one failed row names the file.
const patrolConfigRow = "patrol_config"

// dutyStaleAfter is how old the reconciler's record may be before its duties
// are unreadable. The pass rewrites the record each time it runs, so an older
// record says the pass stopped, not that every duty is fine.
const dutyStaleAfter = 30 * time.Minute

// dutyBackupRow is the backup duty's row when no record judges it: the
// backup-overdue wake reads this row (gt-tovu8m), so it must exist for the
// wake to fire on a missing or unreadable record. Its last run is unrecorded,
// so the wake raises once the duty is past two cadences.
func dutyBackupRow() Job {
	return Job{Name: dutyPrefix + config.ReconcilerDutyBackup, Kind: config.DaemonStepPatrol,
		Cadence: nightlyCadence, State: StateUnknown, Outcome: OutcomeFailed}
}

// dutyRows returns one row per duty in the record the reconciler pass writes
// under the town root. A verdict of ok, due or overdue keeps its state; an
// unknown verdict, and every duty in a record older than dutyStaleAfter, raises
// unknown with a failed outcome, because neither is ok. An absent record is no
// duties recorded yet, so no rows, unless the reconciler patrol is on or its
// config cannot be read (the reconciler is opt-in, so an unreadable config may
// hold it on): then the backup duty is owed and its unknown row is the one row.
// A record that exists but cannot be read is the failed duty:record row and the
// unknown backup row, as doltGCRows does for an unreadable state. A readable
// record always judges the backup duty (observeDatabaseDuties), so a record
// without it says the pass stopped judging backups: the unknown backup row is
// added, so the backup-overdue wake still has a row to fire on.
func dutyRows(townRoot string, now time.Time) []Job {
	record, err := daemon.ReadDutyState(townRoot)
	if errors.Is(err, fs.ErrNotExist) {
		cfg, cfgErr := daemon.ReadPatrolConfig(townRoot)
		if cfgErr != nil || daemon.IsPatrolEnabled(cfg, "reconciler") {
			return []Job{dutyBackupRow()}
		}
		return nil
	}
	if err != nil {
		return []Job{{Name: dutyRecordRow, Kind: config.DaemonStepPatrol, State: StateUnknown, Outcome: OutcomeFailed}, dutyBackupRow()}
	}
	stale := now.Sub(record.At) > dutyStaleAfter
	var rows []Job
	backupJudged := false
	for _, d := range record.Duties {
		backupJudged = backupJudged || d.Name == config.ReconcilerDutyBackup
		j := Job{Name: dutyPrefix + d.Name, Kind: config.DaemonStepPatrol, Cadence: time.Duration(d.LimitSeconds) * time.Second}
		switch {
		case stale:
			j.State, j.Outcome = StateUnknown, OutcomeFailed
		case d.Verdict == reconcile.VerdictOK, d.Verdict == reconcile.VerdictDue:
			j.State, j.Outcome = StateOK, OutcomeOK
		case d.Verdict == reconcile.VerdictOverdue:
			j.State = StateOverdue
		default:
			// VerdictUnknown, and any verdict this list does not know, is a
			// duty whose state cannot be called ok.
			j.State, j.Outcome = StateUnknown, OutcomeFailed
		}
		if lastGood := d.LastGood; !lastGood.IsZero() {
			j.LastRun = &lastGood
		}
		rows = append(rows, j)
	}
	if !backupJudged {
		rows = append(rows, dutyBackupRow())
	}
	return rows
}
