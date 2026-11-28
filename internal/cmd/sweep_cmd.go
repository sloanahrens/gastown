package cmd

import "github.com/spf13/cobra"

// sweepCmd is the parent for the cluster sweep's readers; run alone it names
// the subcommand it needs.
var sweepCmd = &cobra.Command{
	Use:     "sweep",
	GroupID: GroupWork,
	Short:   "Read the cluster sweep's results",
	RunE:    requireSubcommand,
}

func init() {
	rootCmd.AddCommand(sweepCmd)
}
