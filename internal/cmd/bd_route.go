package cmd

import (
	"context"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/bdgateway"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/workspace"
)

func init() {
	bdCmd.AddCommand(bdRouteCmd)
	bdRouteCmd.AddCommand(newRouteSetBackendCmd(beads.RouteBackendDeps{
		FindTown: workspace.FindFromCwdOrError,
		Now:      time.Now,
		Set:      beads.SetRouteBackend,
		Push:     routeBackendPush(os.Getenv, nil),
		Out:      os.Stdout,
	}))
}

// routeBackendPush pushes the town workspace with the settings gt bd workspace push reads.
func routeBackendPush(getenv func(string) string, doer bdgateway.HTTPDoer) func(context.Context, string) (string, error) {
	return gatewayPusherFromEnv(getenv, doer, "", "", "").Push
}

var bdRouteCmd = &cobra.Command{
	Use:   "route",
	Short: "Manage the prefixes the bd gateway routes",
	RunE:  requireSubcommand,
}

func newRouteSetBackendCmd(deps beads.RouteBackendDeps) *cobra.Command {
	var label string
	cmd := &cobra.Command{
		Use:   "set-backend <prefix> <tracker|dolt>",
		Short: "Set one route's backend with a labeled backup",
		Args:  cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			return beads.RunRouteBackend(deps, args[0], args[1], label)
		},
	}
	cmd.Flags().StringVar(&label, "label", "", "Label for the backed-up routes file (required)")
	_ = cmd.MarkFlagRequired("label")
	return cmd
}
