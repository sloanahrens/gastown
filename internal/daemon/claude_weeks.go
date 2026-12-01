package daemon

import (
	"sort"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dashboard"
)

// claudePlanSamplesFromRows turns claude_plan rows into the plan samples the
// weekly history is computed from, oldest first. A row with no time, seven-day
// percentage or seven-day reset is skipped, never read as zero; a missing
// five-hour field reads as zero, the series' reading of one that carried none.
func claudePlanSamplesFromRows(rows []beads.Sample) []dashboard.ClaudePlanSample {
	samples := make([]dashboard.ClaudePlanSample, 0, len(rows))
	for _, r := range rows {
		if r.At.IsZero() || r.SevenDayPct == nil || r.SevenDayResetsAt == nil || r.SevenDayResetsAt.IsZero() {
			continue
		}
		s := dashboard.ClaudePlanSample{T: r.At.Unix(), SevenDay: *r.SevenDayPct, SevenDayResetsAt: r.SevenDayResetsAt.Unix()}
		if r.FiveHourPct != nil {
			s.FiveHour = *r.FiveHourPct
		}
		if r.FiveHourResetsAt != nil && !r.FiveHourResetsAt.IsZero() {
			s.FiveHourResetsAt = r.FiveHourResetsAt.Unix()
		}
		samples = append(samples, s)
	}
	sort.SliceStable(samples, func(i, j int) bool { return samples[i].T < samples[j].T })
	return samples
}
