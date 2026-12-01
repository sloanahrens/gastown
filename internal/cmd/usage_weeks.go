package cmd

import (
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/workspace"
)

func init() {
	usageCmd.AddCommand(newUsageWeeksCmd(workspace.FindFromCwdOrError, time.Now))
}

func newUsageWeeksCmd(findRoot func() (string, error), now func() time.Time) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "weeks",
		Short: "Save the closed weeks of a Claude plan sample series read from stdin",
		Long: `Read the Claude plan sample series on stdin and save its closed weeks into the
town's weekly history. Only closed windows are saved, since the open week's
percentage is not final, and a series with no sample is refused.`,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := runUsageWeeksCommand(cmd.InOrStdin(), findRoot, now(), cmd.OutOrStdout()); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "gt usage weeks: %v\n", err)
				return NewSilentExit(1)
			}
			return nil
		},
	}
	return cmd
}

// runUsageWeeksCommand saves the series read from in under the town findRoot
// names. The town is found before in is read, so a run with no town does not
// consume the series.
func runUsageWeeksCommand(in io.Reader, findRoot func() (string, error), now time.Time, out io.Writer) error {
	townRoot, err := findRoot()
	if err != nil {
		return fmt.Errorf("finding the town: %w", err)
	}
	return runUsageWeeks(in, townRoot, now, out)
}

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
