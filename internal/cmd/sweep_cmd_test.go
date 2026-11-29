package cmd

import "testing"

// TestSweepParentCommand pins the surface the timings subcommand hangs under:
// gt sweep resolves from the root and, run alone, exits 2 rather than printing help.
func TestSweepParentCommand(t *testing.T) {
	t.Parallel()
	c := lookupCommand(rootCmd, []string{"sweep"})
	if c == nil {
		t.Fatal("gt sweep is not registered")
	}
	if c != sweepCmd {
		t.Fatalf("gt sweep resolves to %q, want sweepCmd", c.CommandPath())
	}
	if c.RunE == nil {
		t.Fatal("gt sweep has no RunE; a missing subcommand would print help and exit 0")
	}
	// RunE writes SilenceUsage; run it on a copy (gt-8v6g40).
	cp := *c
	if code := exitCodeForError(cp.RunE(&cp, nil)); code != 2 {
		t.Errorf("gt sweep with no subcommand exits %d, want 2", code)
	}
}
