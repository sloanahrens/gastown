package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dashboard"
)

// claudeWeeksWindowDays is how many days back the weekly history reads the
// claude_plan rows.
const claudeWeeksWindowDays = 90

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

// loadClaudePlanSamples reads the claude_plan rows of the last 90 days from the
// cost samples store, the window ending at the daemon clock, and returns them as
// plan samples, oldest first. A store that does not open or a failed read is an
// error, never an empty answer; no rows in the window is no samples and no error.
func (d *Daemon) loadClaudePlanSamples(ctx context.Context) ([]dashboard.ClaudePlanSample, error) {
	store, err := d.costSampleBeads()
	if err != nil {
		return nil, fmt.Errorf("opening the claude_plan store: %w", err)
	}
	since := d.clk().Now().AddDate(0, 0, -claudeWeeksWindowDays)
	rows, err := store.ReadCostSamples(ctx, beads.SampleKindClaudePlan, since, 0)
	if err != nil {
		return nil, fmt.Errorf("reading the claude_plan rows: %w", err)
	}
	return claudePlanSamplesFromRows(rows), nil
}

// recordClaudeWeeks is the claude-weeks heartbeat step: it saves the closed
// weeks under a background context, the no-argument shape the step table holds.
func (d *Daemon) recordClaudeWeeks() {
	d.saveClaudeWeeks(context.Background())
}

// saveClaudeWeeks records the closed weeks of the claude_plan rows in the town's
// weekly history. No samples writes nothing and logs nothing; a load or save
// failure is logged, and the history is left as it was.
func (d *Daemon) saveClaudeWeeks(ctx context.Context) {
	samples, err := d.loadClaudePlanSamples(ctx)
	if err != nil {
		d.logger.Printf("claude_weeks: %v", err)
		return
	}
	if len(samples) == 0 {
		return
	}
	path := filepath.Join(d.config.TownRoot, ".runtime", "claude-plan", "weeks.jsonl")
	if _, err := dashboard.SaveClaudeWeeks(path, samples, d.clk().Now()); err != nil {
		d.logger.Printf("claude_weeks: saving the closed weeks to %s: %v", path, err)
	}
}
