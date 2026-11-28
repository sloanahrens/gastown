package daemon

import "github.com/steveyegge/gastown/internal/patrolscan"

// eachCutRig runs check for each rig in order, stopping before a rig once d.ctx
// is done. A nil d.ctx stops nothing, and no rigs call nothing (gt-41squ4).
func (d *Daemon) eachCutRig(rigs []string, check func(rig string)) {
	for _, rig := range rigs {
		if d.ctx != nil && d.ctx.Err() != nil {
			return
		}
		check(rig)
	}
}

// logPatrolCutReport logs a cut sweep's report (gt-ntva1l): each finding and
// error line, once, in order, under the patrol_scan prefix. The summary line
// that opens Report.Lines is skipped, so a quiet report logs nothing.
func (d *Daemon) logPatrolCutReport(report patrolscan.Report) {
	for _, line := range report.Lines()[1:] {
		d.logger.Printf("patrol_scan: %s", line)
	}
}
