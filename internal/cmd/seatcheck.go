package cmd

import (
	"io"
	"time"

	"github.com/spf13/cobra"
)

// newSeatCheckReportCmd builds the report command: it parses --since and
// --switch as RFC3339 times and hands them, with its stdout, to run.
func newSeatCheckReportCmd(run func(since, switchAt time.Time, out io.Writer) error) *cobra.Command {
	var since, switchAt string
	cmd := &cobra.Command{
		Use:   "report",
		Short: "Report seat check measurements across a provider switch",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			sinceTime, switchTime, err := parseSeatCheckTimes(since, switchAt)
			if err != nil {
				return err
			}
			return run(sinceTime, switchTime, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&since, "since", "", "RFC3339 start of the report window")
	cmd.Flags().StringVar(&switchAt, "switch", "", "RFC3339 time of the provider switch")
	// Both flags are defined just above; MarkFlagRequired fails only for a name
	// with no flag, so a failure here is a programming error.
	for _, name := range []string{"since", "switch"} {
		if err := cmd.MarkFlagRequired(name); err != nil {
			panic(err)
		}
	}
	return cmd
}
