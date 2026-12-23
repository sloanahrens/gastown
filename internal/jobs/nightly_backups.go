package jobs

import "github.com/steveyegge/gastown/internal/config"

// nightlyBackupsName is the one row the nightly Dolt and town-state backups read
// as (gt-i5952f).
const nightlyBackupsName = "nightly_backups"

// foldNightlyBackups folds the duty:backup and duty:town_state rows into one
// nightly_backups row when the rows hold both, and returns the rows as they are
// otherwise. The folded last run is the older of the two (nil if either is nil),
// its state the worse, and its outcome failed when either failed, ok when both
// are ok, and empty otherwise.
func foldNightlyBackups(rows []Job) []Job {
	backupName := dutyPrefix + config.ReconcilerDutyBackup
	townName := dutyPrefix + config.ReconcilerDutyTownState
	var backup, town Job
	var haveBackup, haveTown bool
	for _, j := range rows {
		switch j.Name {
		case backupName:
			backup, haveBackup = j, true
		case townName:
			town, haveTown = j, true
		}
	}
	if !haveBackup || !haveTown {
		return rows
	}
	out := make([]Job, 0, len(rows)-1)
	for _, j := range rows {
		if j.Name != backupName && j.Name != townName {
			out = append(out, j)
		}
	}
	folded := Job{Name: nightlyBackupsName, Kind: config.DaemonStepPatrol, Cadence: nightlyCadence,
		State: worseState(backup.State, town.State)}
	if backup.LastRun != nil && town.LastRun != nil {
		folded.LastRun = backup.LastRun
		if town.LastRun.Before(*backup.LastRun) {
			folded.LastRun = town.LastRun
		}
	}
	switch {
	case backup.Outcome == OutcomeFailed || town.Outcome == OutcomeFailed:
		folded.Outcome = OutcomeFailed
	case backup.Outcome == OutcomeOK && town.Outcome == OutcomeOK:
		folded.Outcome = OutcomeOK
	}
	return append(out, folded)
}

// worseState is the state that reads worse of two: unknown, then overdue, then
// never_run, then ok.
func worseState(a, b State) State {
	if stateRank(b) > stateRank(a) {
		return b
	}
	return a
}

// stateRank orders the states worst highest. A state the order does not name
// ranks as unknown, so a row this fold cannot read never reads as ok.
func stateRank(s State) int {
	switch s {
	case StateOK:
		return 0
	case StateNeverRun:
		return 1
	case StateOverdue:
		return 2
	}
	return 3
}
