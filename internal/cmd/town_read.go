package cmd

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/townread"
	"github.com/steveyegge/gastown/internal/workspace"
)

var townReadCmd = &cobra.Command{
	Use:          "read <name> [args...]",
	Short:        "Print the last 200 lines of one listed town log or record file",
	Args:         cobra.MinimumNArgs(1),
	SilenceUsage: true, // a refusal prints no usage, so stdout holds the file's lines alone
	RunE: func(cmd *cobra.Command, args []string) error {
		return runTownRead(cmd.OutOrStdout(), args, workspace.FindFromCwdOrError)
	},
}

func init() {
	townCmd.AddCommand(townReadCmd)
}

// runTownRead writes the last 200 lines of the file that args names, under the town find returns, to out, and nothing on an error.
func runTownRead(out io.Writer, args []string, find func() (string, error)) error {
	town, err := find()
	if err != nil {
		return fmt.Errorf("finding the town: %w", err)
	}
	if err := townread.Read(out, town, args[0], args[1:], 200, nil); err != nil {
		return fmt.Errorf("reading %s: %w", args[0], err)
	}
	return nil
}
