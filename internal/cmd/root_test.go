package cmd

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// usageProbeRoot builds a fresh root whose only pre-run is the rule's seam,
// persistentPreRunE around a fake body, over one throwaway subcommand: a test
// reads cobra's output without the real pre-run or its process state.
// bodyCalls counts the body's runs.
func usageProbeRoot(t *testing.T, setup func(*testing.T, *cobra.Command), runE func(*cobra.Command, []string) error) (root, probe *cobra.Command, out *bytes.Buffer, bodyCalls *int) {
	t.Helper()
	calls := 0
	root = &cobra.Command{
		Use: "gt",
		PersistentPreRunE: persistentPreRunE(func(*cobra.Command, []string) error {
			calls++
			return nil
		}),
	}
	probe = &cobra.Command{Use: "version", RunE: runE}
	if setup != nil {
		setup(t, probe)
	}
	root.AddCommand(probe)
	out = &bytes.Buffer{}
	root.SetOut(out)
	root.SetErr(out)
	return root, probe, out, &calls
}

// TestRootSilencesUsageAfterParse pins the root rule gt-li1y8b set: a command
// that fails after its arguments parsed prints its error and no usage block,
// and a mistake in the command line keeps the usage block. Cobra reports an
// unknown flag or a wrong argument count before the root pre-run, but checks
// required flags and flag groups after it, so the pre-run runs those checks
// itself first.
func TestRootSilencesUsageAfterParse(t *testing.T) {
	t.Parallel()

	refused := errors.New("probe: refused after its arguments parsed")
	runE := func(*cobra.Command, []string) error { return refused }

	requiredFlag := func(t *testing.T, c *cobra.Command) {
		t.Helper()
		c.Flags().String("needed", "", "")
		if err := c.MarkFlagRequired("needed"); err != nil {
			t.Fatalf("marking --needed required: %v", err)
		}
	}
	exclusiveFlags := func(t *testing.T, c *cobra.Command) {
		t.Helper()
		c.Flags().String("one", "", "")
		c.Flags().String("two", "", "")
		c.MarkFlagsMutuallyExclusive("one", "two")
	}

	cases := []struct {
		name      string
		args      []string
		setup     func(*testing.T, *cobra.Command)
		wantUsage bool
	}{
		{name: "a RunE failure prints its error and no usage"},
		{name: "an unknown flag keeps the usage", args: []string{"--no-such-flag"}, wantUsage: true},
		{name: "a missing required flag keeps the usage", setup: requiredFlag, wantUsage: true},
		{name: "conflicting flags keep the usage", args: []string{"--one=a", "--two=b"}, setup: exclusiveFlags, wantUsage: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, _, out, bodyCalls := usageProbeRoot(t, tc.setup, runE)
			root.SetArgs(append([]string{"version"}, tc.args...))
			if err := root.Execute(); err == nil {
				t.Fatal("Execute() = nil, want the probe's failure")
			}
			if got := strings.Contains(out.String(), "Usage:"); got != tc.wantUsage {
				t.Errorf("usage block printed = %v, want %v; output:\n%s", got, tc.wantUsage, out)
			}
			// The wrapper runs the body only once the command line is valid.
			if got, want := *bodyCalls > 0, !tc.wantUsage; got != want {
				t.Errorf("pre-run body called = %v, want %v", got, want)
			}
			if !tc.wantUsage && !strings.Contains(out.String(), refused.Error()) {
				t.Errorf("output does not hold the failure %q:\n%s", refused, out)
			}
		})
	}

	// A typo'd subcommand is a command-line mistake too: requireSubcommand
	// turns the usage block back on, so the parent's usage prints under the
	// error.
	t.Run("a typo'd subcommand keeps the parent's usage", func(t *testing.T) {
		root, parent, out, _ := usageProbeRoot(t, nil, requireSubcommand)
		parent.AddCommand(&cobra.Command{Use: "child", Run: func(*cobra.Command, []string) {}})
		root.SetArgs([]string{"version", "chidl"})
		if err := root.Execute(); err == nil {
			t.Fatal("a typo'd subcommand = success, want exit status 2")
		}
		if !strings.Contains(out.String(), "Usage:") {
			t.Errorf("a typo'd subcommand printed no usage block:\n%s", out)
		}
	})
}

func TestCheckHelpFlag(t *testing.T) {
	t.Parallel()
	// Create a test command
	testCmd := &cobra.Command{
		Use:   "test",
		Short: "Test command",
		Long:  "This is a test command for testing checkHelpFlag.",
	}

	tests := []struct {
		name        string
		args        []string
		wantHelped  bool
		description string
	}{
		{
			name:        "--help as first arg",
			args:        []string{"--help"},
			wantHelped:  true,
			description: "should show help when --help is first argument",
		},
		{
			name:        "-h as first arg",
			args:        []string{"-h"},
			wantHelped:  true,
			description: "should show help when -h is first argument",
		},
		{
			name:        "--help with other args after",
			args:        []string{"--help", "something"},
			wantHelped:  true,
			description: "should show help when --help is first, ignoring rest",
		},
		{
			name:        "no args",
			args:        []string{},
			wantHelped:  false,
			description: "should not show help with no args",
		},
		{
			name:        "regular args",
			args:        []string{"abc123", "--json"},
			wantHelped:  false,
			description: "should not show help with regular args",
		},
		{
			name:        "--help NOT first - false positive prevention",
			args:        []string{"-m", "--help"},
			wantHelped:  false,
			description: "should NOT show help when --help is not first (e.g., commit -m '--help')",
		},
		{
			name:        "-h NOT first - false positive prevention",
			args:        []string{"something", "-h"},
			wantHelped:  false,
			description: "should NOT show help when -h is not first",
		},
		{
			name:        "--help after -- separator",
			args:        []string{"--", "--help"},
			wantHelped:  false,
			description: "should NOT show help when --help is after -- (passed to underlying tool)",
		},
		{
			name:        "similar but not help flag",
			args:        []string{"--helper"},
			wantHelped:  false,
			description: "should not match --helper as help flag",
		},
		{
			name:        "help without dashes",
			args:        []string{"help"},
			wantHelped:  false,
			description: "should not match 'help' without dashes",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			helped, err := checkHelpFlag(testCmd, tt.args)
			if err != nil {
				t.Errorf("checkHelpFlag() returned error: %v", err)
			}
			if helped != tt.wantHelped {
				t.Errorf("checkHelpFlag(%v) helped = %v, want %v (%s)",
					tt.args, helped, tt.wantHelped, tt.description)
			}
		})
	}
}

func TestCheckHelpFlag_EdgeCases(t *testing.T) {
	t.Parallel()
	testCmd := &cobra.Command{
		Use:   "test",
		Short: "Test command",
	}

	// Test that we correctly handle edge cases that could cause panics or unexpected behavior
	t.Run("nil-like empty slice", func(t *testing.T) {
		var args []string
		helped, err := checkHelpFlag(testCmd, args)
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		if helped {
			t.Error("should not show help for nil/empty args")
		}
	})

	t.Run("single empty string arg", func(t *testing.T) {
		args := []string{""}
		helped, err := checkHelpFlag(testCmd, args)
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		if helped {
			t.Error("should not show help for empty string arg")
		}
	})
}

// TestSilenceSilentExits pins the rule silenceSilentExits applies to a tree: a
// SilentExitError ends the command with its code and prints nothing, while any
// other error still prints. The tree is built here, not rootCmd, so no real
// command runs.
func TestSilenceSilentExits(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		err     error  // what the leaf returns; Execute must return it unchanged
		wantErr string // text the error writer must hold; "" means nothing
	}{
		{name: "a silent exit prints nothing", err: NewSilentExit(3)},
		{name: "a plain error still prints", err: errors.New("boom"), wantErr: "Error: boom"},
		{name: "success prints nothing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := &cobra.Command{Use: "gt"}
			root.AddCommand(&cobra.Command{
				Use:  "leaf",
				RunE: func(*cobra.Command, []string) error { return tc.err },
			})
			silenceSilentExits(root)
			var stdout, stderr bytes.Buffer
			root.SetOut(&stdout)
			root.SetErr(&stderr)
			root.SetArgs([]string{"leaf"})

			if err := root.Execute(); err != tc.err {
				t.Fatalf("Execute() = %v, want %v unchanged", err, tc.err)
			}
			switch {
			case tc.wantErr == "" && stderr.Len() != 0:
				t.Fatalf("stderr = %q, want nothing", stderr.String())
			case tc.wantErr != "" && !strings.Contains(stderr.String(), tc.wantErr):
				t.Fatalf("stderr = %q, want it to contain %q", stderr.String(), tc.wantErr)
			}
		})
	}
}
