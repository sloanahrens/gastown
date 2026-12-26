package cmd

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/doctor"
)

// TestRegisterWrapHostCommands: registerWrapHostCommands registers the
// wrap-host-commands check from the default doctor set, and a home lookup
// that fails leaves the check warning instead of passing as if no wrapper
// config existed (gt-ze01qw).
func TestRegisterWrapHostCommands(t *testing.T) {
	t.Parallel()
	d := doctor.NewDoctor()
	registerWrapHostCommands(d)
	checks := d.Checks()
	if len(checks) != 1 || checks[0].Name() != "wrap-host-commands" {
		t.Fatalf("registered %d checks, want one wrap-host-commands", len(checks))
	}

	found := false
	for _, c := range newDoctorForCommand("").Checks() {
		if c.Name() == "wrap-host-commands" {
			found = true
		}
	}
	if !found {
		t.Fatal("the default doctor set does not include wrap-host-commands")
	}

	bad := doctor.NewDoctor()
	registerWrapHostCommandsIn(bad, func() (string, error) { return "/stale-home", errors.New("HOME is unset") })
	if len(bad.Checks()) != 1 {
		t.Fatalf("registerWrapHostCommandsIn registered %d checks, want 1", len(bad.Checks()))
	}
	if r := bad.Checks()[0].Run(&doctor.CheckContext{}); r.Status != doctor.StatusWarning {
		t.Errorf("status with an undetermined home = %v (%s), want Warning", r.Status, r.Message)
	}
}
