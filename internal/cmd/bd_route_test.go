package cmd

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/beads"
)

// TestBdRouteSetBackendWiring: set-backend passes its prefix, backend and label to Set and prints the route line.
func TestBdRouteSetBackendWiring(t *testing.T) {
	t.Parallel()
	const backup = "/town/.beads/routes.jsonl.bak-20261220T150405.123456789Z-flip"
	var out bytes.Buffer
	var gotDir, gotPrefix, gotBackend, gotStamp string
	deps := beads.RouteBackendDeps{
		FindTown: func() (string, error) { return "/town", nil },
		Now:      func() time.Time { return time.Date(2026, 12, 20, 15, 4, 5, 123456789, time.UTC) },
		Set: func(beadsDir, prefix, backend, stamp string) (beads.RouteBackendChange, error) {
			gotDir, gotPrefix, gotBackend, gotStamp = beadsDir, prefix, backend, stamp
			return beads.RouteBackendChange{Prefix: prefix, Was: beads.BackendDolt, Now: backend, Backup: backup}, nil
		},
		Push: func(context.Context, string) (string, error) { return "abc123", nil },
		Out:  &out,
	}
	root := &cobra.Command{Use: "gt", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(newRouteSetBackendCmd(deps))
	root.SetArgs([]string{"set-backend", "al-", "tracker", "--label", "flip"})
	if err := root.Execute(); err != nil {
		t.Fatalf("gt bd route set-backend: %v", err)
	}
	if gotDir != "/town/.beads" || gotPrefix != "al-" || gotBackend != beads.BackendTracker || gotStamp != "20261220T150405.123456789Z-flip" {
		t.Errorf("Set args = %q %q %q %q, want /town/.beads, al-, tracker and the stamped label", gotDir, gotPrefix, gotBackend, gotStamp)
	}
	if got := out.String(); got != "route al-: backend dolt -> tracker; backup "+backup+"\nworkspace abc123\n" {
		t.Errorf("output = %q, want the route line and the workspace line", got)
	}
}
