package cmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// TestSweepTimingsCommand pins gt sweep timings' surface and its town refusal (gt-mqwf02).
func TestSweepTimingsCommand(t *testing.T) {
	t.Parallel()
	if c := lookupCommand(rootCmd, []string{"sweep", "timings"}); c != sweepTimingsCmd {
		t.Fatalf("gt sweep timings resolves to %v, want sweepTimingsCmd", c)
	}
	for _, args := range [][]string{{}, {"gastown", "extra"}} {
		if err := sweepTimingsCmd.Args(sweepTimingsCmd, args); err == nil {
			t.Errorf("Args(%q) = nil, want a refusal", args)
		}
	}
	if err := sweepTimingsCmd.Args(sweepTimingsCmd, []string{"gastown"}); err != nil {
		t.Errorf("Args with one rig = %v, want nil", err)
	}
	if f := sweepTimingsCmd.Flags().Lookup("run"); f == nil || f.Value.Type() != "string" {
		t.Errorf("the --run flag is %v, want a string flag", f)
	}
	err := runSweepTimingsCmdWith(&cobra.Command{}, []string{"gastown"}, func() (string, error) {
		return "", errors.New("not in a Gas Town workspace")
	})
	if err == nil || !strings.Contains(err.Error(), "sweep timings: not in a Gas Town workspace") {
		t.Fatalf("no town: err = %v, want the town lookup's failure under the command's name", err)
	}
}
