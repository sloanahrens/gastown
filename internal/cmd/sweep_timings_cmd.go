package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/workspace"
)

var sweepTimingsRun string

var sweepTimingsCmd = &cobra.Command{
	Use:   "timings <rig>",
	Short: "Print one cluster sweep run's timing lines",
	Long:  "Print one cluster sweep run's timing lines: the rig's newest run with timings, or the run --run names.",
	Args:  cobra.ExactArgs(1),
	RunE:  runSweepTimingsCmd,
}

func init() {
	sweepTimingsCmd.Flags().StringVar(&sweepTimingsRun, "run", "", "The run to print; the rig's newest run with timings when not given")
	sweepCmd.AddCommand(sweepTimingsCmd)
}

func runSweepTimingsCmd(cmd *cobra.Command, args []string) error {
	return runSweepTimingsCmdWith(cmd, args, workspace.FindFromCwdOrError)
}

// runSweepTimingsCmdWith takes the town lookup as a parameter, so a test can fail it.
func runSweepTimingsCmdWith(cmd *cobra.Command, args []string, findTown func() (string, error)) error {
	townRoot, err := findTown()
	if err != nil {
		return fmt.Errorf("sweep timings: %w", err)
	}
	return executeSweepTimings(cmd.OutOrStdout(), cmd.ErrOrStderr(), daemon.LoadPatrolConfig(townRoot), args[0], sweepTimingsRun)
}
