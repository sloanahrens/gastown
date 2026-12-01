package cmd

import (
	"fmt"
	"io"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
)

// runUsageWeeks saves the closed weeks of the Claude plan sample series read
// from in into the town's weekly history, and prints how many rows the save
// added or raised. A series that holds no sample is refused before anything is
// written: an empty series would otherwise save nothing and read as success,
// hiding a reader that fed it the wrong file. Every failure of the read, the
// save or the print is returned for the caller to set the exit.
func runUsageWeeks(in io.Reader, townRoot string, now time.Time, out io.Writer) error {
	samples, err := dashboard.ParseClaudePlanSeries(in)
	if err != nil {
		return fmt.Errorf("reading the sample series: %w", err)
	}
	if len(samples) == 0 {
		return fmt.Errorf("the sample series holds no sample")
	}
	saved, err := dashboard.SaveClaudeWeeks(dashboardClaudePlanWeeksPath(townRoot), samples, now)
	if err != nil {
		return fmt.Errorf("saving the weekly closeouts: %w", err)
	}
	if _, err := fmt.Fprintf(out, "usage weeks: saved %d\n", saved); err != nil {
		return fmt.Errorf("writing the saved count: %w", err)
	}
	return nil
}
