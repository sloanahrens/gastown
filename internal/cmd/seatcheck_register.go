package cmd

import (
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/workspace"
)

var seatCheckCmd = &cobra.Command{Use: "seat-check", GroupID: GroupDiag, Short: "Measure seat checks across a provider switch", RunE: requireSubcommand}

func init() {
	seatCheckCmd.AddCommand(newSeatCheckReportCmd(runSeatCheckReportForRig))
	rootCmd.AddCommand(seatCheckCmd)
}

// runSeatCheckReportForRig lists the current rig's closed beads from the rig's beads store and writes the report.
func runSeatCheckReportForRig(since, switchAt time.Time, out io.Writer) error {
	return seatCheckReportIn(workspace.FindFromCwdOrError, findCurrentRig, since, switchAt, out)
}

// seatCheckReportIn finds the town root and the rig through the two lookups,
// lists that rig's closed beads from its beads store and writes the report.
// findRig has findCurrentRig's shape so production passes it as is.
func seatCheckReportIn(findTown func() (string, error), findRig func(townRoot string) (string, *rig.Rig, error), since, switchAt time.Time, out io.Writer) error {
	townRoot, err := findTown()
	if err != nil {
		return fmt.Errorf("finding the town root: %w", err)
	}
	rigName, _, err := findRig(townRoot)
	if err != nil {
		return fmt.Errorf("finding the current rig: %w", err)
	}
	store := beads.NewWithBeadsDir(townRoot, doltserver.FindRigBeadsDir(townRoot, rigName))
	list := func(from time.Time) ([]seatCheckBead, error) { return listClosedBeadsSince(store, from) }
	return runSeatCheckReport(list, since, switchAt, out)
}
