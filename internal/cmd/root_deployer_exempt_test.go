package cmd

import (
	"testing"
)

// TestDeployerCommandsAreBeadsExempt pins that the deployer commands skip the
// root bd version probe: the deployer runner runs as a user whose PATH has no
// bd, and no deployer command calls it. The parent town command keeps the check.
func TestDeployerCommandsAreBeadsExempt(t *testing.T) {
	t.Parallel()

	if !isCommandOrAncestorExempt(townDeployerServeCmd, beadsExemptCommands) {
		t.Error("gt town deployer serve must skip the bd version check: the runner's user has no bd")
	}
	if isCommandOrAncestorExempt(townCmd, beadsExemptCommands) {
		t.Error("gt town must keep the bd version check")
	}
	if beadsExemptCommands["serve"] || beadsExemptCommands["town"] {
		t.Error("beadsExemptCommands must name deployer, not serve or town")
	}
}
