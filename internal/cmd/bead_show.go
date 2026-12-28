package cmd

import "github.com/spf13/cobra"

// bead_show.go is `gt bead show`: the read behind gt show in the bead namespace.
var beadShowCmd = newBeadShowCmd()

func newBeadShowCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:                "show <bead-id> [flags]",
		Short:              "Show details of a bead",
		Long:               `Print a bead's full details as 'gt show' does, passing every flag through to bd show.`,
		DisableFlagParsing: true, // Pass all flags through to bd show
		SilenceUsage:       true, // bd show prints no usage; a failure stays the message bd wrote
		RunE:               runShow,
	}
	cmd.Flags().Bool("json", false, "Print the bead as JSON")
	return cmd
}
