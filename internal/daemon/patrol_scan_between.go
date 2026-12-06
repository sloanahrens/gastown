package daemon

import "time"

// patrolScanRecordSweepSlow is the record pass duration that gets logged (gt-xgcjk3).
const patrolScanRecordSweepSlow = 5 * time.Second

// runBetweenPassSweeps runs the cut sweep, then the sandbox record pass, between
// full patrol passes; a nil cuts is skipped (gt-xgcjk3).
func runBetweenPassSweeps(cuts, records func(), now func() time.Time, logf func(format string, args ...any)) {
	if cuts != nil {
		cuts()
	}
	if records == nil {
		return
	}
	start := now()
	records()
	if took := now().Sub(start); took >= patrolScanRecordSweepSlow {
		logf("patrol_scan: sandbox record sweep took %s", took)
	}
}
