package cmd

import (
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/workspace"
)

var seatCheckCmd = &cobra.Command{Use: "seat-check", GroupID: GroupDiag, Short: "Measure seat checks across a provider switch", RunE: requireSubcommand}

func init() {
	seatCheckCmd.AddCommand(newSeatCheckReportCmd(runSeatCheckReportForRig))
	rootCmd.AddCommand(seatCheckCmd)
}

// runSeatCheckReportForRig lists the current rig's closed beads from the rig's beads store and writes the report.
func runSeatCheckReportForRig(since, switchAt time.Time, out io.Writer) error {
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("finding the town root: %w", err)
	}
	rigName, _, err := findCurrentRig(townRoot)
	if err != nil {
		return fmt.Errorf("finding the current rig: %w", err)
	}
	store := beads.NewWithBeadsDir(townRoot, doltserver.FindRigBeadsDir(townRoot, rigName))
	list := func(from time.Time) ([]seatCheckBead, error) { return listClosedBeadsSince(store, from) }
	return runSeatCheckReport(list, since, switchAt, out)
}
