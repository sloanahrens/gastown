package cmd

import "github.com/spf13/cobra"

// holdInFlight lists cmd and its args as in flight in the town findTown returns
// when inFlightLabel lists the command and a town is found; an unlisted command
// or no town registers nothing, and a draining town's refusal is returned.
func holdInFlight(cmd *cobra.Command, args []string, findTown func() string) error {
	label, ok := inFlightLabel(cmd, args)
	if !ok {
		return nil
	}
	town := findTown()
	if town == "" {
		return nil
	}
	return keepInFlight(town, label)
}
