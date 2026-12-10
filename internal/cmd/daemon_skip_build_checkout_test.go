package cmd

import (
	"testing"

	"github.com/spf13/cobra"
)

func TestRegisterSkipBuildCheckoutFlag(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{}
	registerSkipBuildCheckoutFlag(cmd)
	f := cmd.Flags().Lookup(skipBuildCheckoutFlag)
	if f == nil || !f.Hidden || f.DefValue != "false" || f.Value.Type() != "bool" {
		t.Fatalf("--%s is %+v; want a hidden bool flag, default false", skipBuildCheckoutFlag, f)
	}
}

// TestDaemonRunRegistersTheSkipBuildCheckoutFlag reads daemonRunCmd and never
// writes it: it is process-wide state that a parallel test must not set.
func TestDaemonRunRegistersTheSkipBuildCheckoutFlag(t *testing.T) {
	t.Parallel()
	f := daemonRunCmd.Flags().Lookup(skipBuildCheckoutFlag)
	if f == nil || !f.Hidden || f.DefValue != "false" || f.Value.Type() != "bool" {
		t.Fatalf("gt daemon run --%s is %+v; want a hidden bool flag, default false", skipBuildCheckoutFlag, f)
	}
	for path := range bdHandshakeGatedCommands {
		if path != "gt daemon run" && findCommand(t, path).Flags().Lookup(skipBuildCheckoutFlag) != nil {
			t.Errorf("%q registers --%s; only gt daemon run may", path, skipBuildCheckoutFlag)
		}
	}
}

func TestCommandFlagSet(t *testing.T) {
	t.Parallel()
	rows := map[string]struct {
		reg  func(*cobra.Command)
		set  string
		want bool
	}{
		"set":        {registerSkipBuildCheckoutFlag, "true", true},
		"unset":      {registerSkipBuildCheckoutFlag, "", false},
		"false":      {registerSkipBuildCheckoutFlag, "false", false},
		"absent":     {nil, "", false},
		"not a bool": {func(c *cobra.Command) { c.Flags().String(skipBuildCheckoutFlag, "true", "") }, "", false},
	}
	for name, row := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := &cobra.Command{}
			if row.reg != nil {
				row.reg(cmd)
			}
			if row.set != "" {
				if err := cmd.Flags().Set(skipBuildCheckoutFlag, row.set); err != nil {
					t.Fatalf("set --%s: %v", skipBuildCheckoutFlag, err)
				}
			}
			if got := commandFlagSet(cmd, skipBuildCheckoutFlag); got != row.want {
				t.Errorf("commandFlagSet on %s = %v, want %v", name, got, row.want)
			}
		})
	}
}
