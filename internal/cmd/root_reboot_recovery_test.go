package cmd

import (
	"testing"

	"github.com/spf13/cobra"
)

// TestRebootRecoveryCommandsAreBeadsExempt pins that the reboot-recovery
// commands skip the root bd version probe. They run while the daemon pod is
// down, when the Mac's bd is the pod wrapper and its version cannot be read.
// The parent town command keeps the check.
func TestRebootRecoveryCommandsAreBeadsExempt(t *testing.T) {
	t.Parallel()

	var start *cobra.Command
	for _, c := range townVmsCmd.Commands() {
		if c.Name() == "start" {
			start = c
		}
	}
	if start == nil {
		t.Fatal("town vms has no start subcommand")
	}
	if !isCommandOrAncestorExempt(townRebootCheckCmd, beadsExemptCommands) {
		t.Error("gt town reboot-check must skip the bd version check: it runs while the pod is down")
	}
	if !isCommandOrAncestorExempt(start, beadsExemptCommands) {
		t.Error("gt town vms start must skip the bd version check: it runs while the pod is down")
	}
	if isCommandOrAncestorExempt(townCmd, beadsExemptCommands) {
		t.Error("gt town must keep the bd version check")
	}
}
