package daemon

import "github.com/steveyegge/gastown/internal/patrolscan"

// logPatrolCutReport logs a cut sweep's report (gt-ntva1l): each finding and
// error line, once, in order, under the patrol_scan prefix. The summary line
// that opens Report.Lines is skipped, so a quiet report logs nothing.
func (d *Daemon) logPatrolCutReport(report patrolscan.Report) {
	for _, line := range report.Lines()[1:] {
		d.logger.Printf("patrol_scan: %s", line)
	}
}
