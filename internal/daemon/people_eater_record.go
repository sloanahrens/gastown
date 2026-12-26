package daemon

import "github.com/steveyegge/gastown/internal/peopleeater"

// recordPeopleEaterWeekly records a weekly report the caller already fetched, with At set to the daemon's clock. A write error is logged as people_eater: weekly report: and not returned (gt-ym0s0a).
func (d *Daemon) recordPeopleEaterWeekly(w peopleeater.Weekly) {
	if err := peopleeater.WriteWeekly(d.config.TownRoot, peopleeater.WeeklyRecord{At: d.clk().Now(), Weekly: w}); err != nil {
		d.logger.Printf("people_eater: weekly report: %v", err)
	}
}
