package cmd

import "github.com/spf13/cobra"

// polecatIdentityCmd is the retired identity command group: agent beads are
// no longer created, listed, shown, renamed or removed (gt-a6g, P5). Only the
// delete-only reconcile remains, to remove the legacy town records.
var polecatIdentityCmd = &cobra.Command{
	Use:     "identity",
	Aliases: []string{"id"},
	Short:   "Delete the retired agent-bead records",
	Long: `The identity commands are retired: an agent bead is a display mirror of a seat's
intent record, and nothing creates, lists, shows, renames or removes one.

Only the delete-only reconcile remains, to remove the legacy town records.`,
	RunE: requireSubcommand,
}

func init() {
	polecatCmd.AddCommand(polecatIdentityCmd)
}
