package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/townhealth"
)

// latencyHealthRead returns the read the Dolt panel runs for the registered
// latency section.
func latencyHealthRead(t *testing.T) doltSectionRead {
	t.Helper()
	for _, r := range doltSections.snapshot() {
		if r.key == "latency" {
			return r.read
		}
	}
	t.Fatal("no latency section is registered with the Dolt panel")
	return nil
}

// The registered section draws the dolt field of the health report the daemon
// recorded under the town root, with no connection of its own.
func TestDoltLatencySectionReadsTheRecordedPing(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	now := time.Unix(1_700_000_000, 0)
	report := townhealth.Report{At: now, Fields: []townhealth.Field{
		{Name: townhealth.FieldDolt, Verdict: townhealth.Green, Value: "p50 3ms"},
	}}
	if err := townhealth.Write(root, report); err != nil {
		t.Fatalf("write health report: %v", err)
	}

	got, err := latencyHealthRead(t)(withDoltTownRoot(context.Background(), root), now)
	if err != nil {
		t.Fatalf("the latency section: %v", err)
	}
	if len(got.Rows) != 1 || got.Rows[0][0] != "p50 3ms" {
		t.Errorf("the section's rows are %v, want the recorded value p50 3ms", got.Rows)
	}
}

// A town root with no health file, and a health file that is not JSON, are
// each the section's error.
func TestDoltLatencySectionBadHealthFileIsAnError(t *testing.T) {
	t.Parallel()

	garbled := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(townhealth.Path(garbled)), 0o755); err != nil {
		t.Fatalf("mkdir runtime dir: %v", err)
	}
	if err := os.WriteFile(townhealth.Path(garbled), []byte("{"), 0o600); err != nil {
		t.Fatalf("write health file: %v", err)
	}
	cases := []struct{ name, root string }{
		{name: "no health file", root: t.TempDir()},
		{name: "not JSON", root: garbled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := withDoltTownRoot(context.Background(), tc.root)
			if _, err := latencyHealthRead(t)(ctx, time.Unix(1_700_000_000, 0)); err == nil {
				t.Error("the section read a health file it could not load; want its error")
			}
		})
	}
}

// A read whose context carries no town root has no report to read.
func TestDoltLatencySectionNeedsATownRoot(t *testing.T) {
	t.Parallel()

	_, err := latencyHealthRead(t)(context.Background(), time.Unix(1_700_000_000, 0))
	if !errors.Is(err, errNoDoltLatencyTownRoot) {
		t.Errorf("the read's error is %v, want errNoDoltLatencyTownRoot", err)
	}
}
