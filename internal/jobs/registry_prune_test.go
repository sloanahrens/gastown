package jobs

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/jobledger"
)

// TestRegistryPruneRow: the prune's row is judged from the run ledger. A run past
// its next due reads overdue, a failed run reads failed, and no run gives no row.
func TestRegistryPruneRow(t *testing.T) {
	t.Parallel()
	start, end := testNow.Add(-2*time.Hour), testNow.Add(-time.Hour)
	pastDue, futureDue := testNow.Add(-time.Minute), testNow.Add(time.Hour)
	tests := []struct {
		name    string
		run     *jobledger.Run
		state   State
		outcome Outcome
	}{
		{"run past its next due reads overdue", &jobledger.Run{StartedAt: start, EndedAt: end, Outcome: "ok", NextDue: &pastDue}, StateOverdue, OutcomeOK},
		{"run within its cadence reads ok", &jobledger.Run{StartedAt: start, EndedAt: end, Outcome: "ok"}, StateOK, OutcomeOK},
		{"failed run reads failed", &jobledger.Run{StartedAt: start, EndedAt: end, Outcome: "failed", NextDue: &futureDue}, StateOK, OutcomeFailed},
		{"no run gives no row", nil, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if tc.run != nil {
				run := *tc.run
				run.Job = registryPruneName
				appendLedgerRuns(t, root, run)
			}
			jobs, err := List(root, Options{}, testNow)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			row, ok := findJob(jobs, registryPruneName)
			if tc.run == nil {
				if ok {
					t.Errorf("row = %+v, want no row with no run in the ledger", row)
				}
				return
			}
			if !ok {
				t.Fatalf("no %q row in %d rows", registryPruneName, len(jobs))
			}
			if row.State != tc.state || row.Outcome != tc.outcome {
				t.Errorf("row = %s/%s, want %s/%s", row.State, row.Outcome, tc.state, tc.outcome)
			}
		})
	}
}

// TestRegistryPruneRowUnreadableLedger: a ledger that cannot be read gives the
// prune's row unknown and failed, as the disk maintenance ledger row is.
func TestRegistryPruneRowUnreadableLedger(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, row Job) {
		t.Helper()
		if row.State != StateUnknown || row.Outcome != OutcomeFailed {
			t.Errorf("row = %s/%s, want unknown/failed", row.State, row.Outcome)
		}
	}
	root := t.TempDir()
	// A directory where the live ledger file belongs: the ledger is there, but
	// every read of it fails.
	if err := os.MkdirAll(filepath.Join(root, ".runtime", "jobs", "runs.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	jobs, err := List(root, Options{}, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	row, ok := findJob(jobs, registryPruneName)
	if !ok {
		t.Fatalf("no %q row in %d rows", registryPruneName, len(jobs))
	}
	check(t, row)

	// A town root the ledger refuses reads the same way: the row is never a
	// clean absence.
	rows := registryPruneRows("", testNow)
	if len(rows) != 1 {
		t.Fatalf("got %d rows for an empty town root, want the unknown row", len(rows))
	}
	check(t, rows[0])
}
