package jobs

import (
	"time"

	"github.com/steveyegge/gastown/internal/update"
)

const (
	// updateJobName is the daemon patrol that runs gt update.
	updateJobName = "update"
	// nightlyCadence is 24 hours, the cadence the daily jobs are due on;
	// no clock window sets it.
	nightlyCadence = 24 * time.Hour
)

// updateOutcomeTable maps every outcome the update package defines to the job
// row's outcome. Only a run that finished ok is ok; a run that did not finish
// cleanly did not succeed.
var updateOutcomeTable = map[update.Outcome]Outcome{
	update.OutcomeOK:          OutcomeOK,
	update.OutcomeRunning:     OutcomeFailed,
	update.OutcomePartial:     OutcomeFailed,
	update.OutcomeAborted:     OutcomeFailed,
	update.OutcomeFailed:      OutcomeFailed,
	update.OutcomeInterrupted: OutcomeFailed,
}

// updateOutcome is the job row's outcome for an update run. An outcome the
// table does not know is failed: a run this list cannot read did not succeed.
func updateOutcome(o update.Outcome) Outcome {
	if mapped, ok := updateOutcomeTable[o]; ok {
		return mapped
	}
	return OutcomeFailed
}

// updateHistory returns the newest finished update run, if any. It is the file
// the update runner appends to; a missing file is an empty history.
func updateHistory(townRoot string) ([]update.HistoryLine, error) {
	return update.ReadHistory(update.Dir(townRoot), 1)
}

// applyUpdateRun fills the update row from the newest finished update run and
// returns its state. An unreadable history or a run with no end time is
// unknown: neither may show as never_run or ok.
func applyUpdateRun(j *Job, history []update.HistoryLine, historyErr error, now time.Time) State {
	if historyErr == nil && len(history) > 0 {
		run := history[0]
		if run.EndedAt.IsZero() {
			return StateUnknown
		}
		at := run.EndedAt
		j.LastRun = &at
		j.Outcome = updateOutcome(run.Outcome)
		var total int64
		for _, ms := range run.DurationsMS {
			total += ms
		}
		j.Stats = map[string]int64{"duration_ms": total}
	}
	return stateOf(*j, historyErr != nil, false, now)
}
