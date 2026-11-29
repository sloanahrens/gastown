package daemon

import (
	"errors"
	"strings"
	"testing"
)

// TestReconcilerArchiveFailureFound pins that a failed commits export and a
// failed events export are each named, in database name order.
func TestReconcilerArchiveFailureFound(t *testing.T) {
	t.Parallel()
	outcomes := map[string]archiveDatabaseOutcome{
		"alpha": {commits: archiveExportOutcome{stop: archiveStopFailed, err: errors.New("alpha refused")}, events: archiveExportOutcome{stop: archiveStopFailed, err: errors.New("events refused")}},
		"beta":  {commits: archiveExportOutcome{stop: archiveStopFailed, err: errors.New("beta refused")}},
	}
	err := archiveStepFailure(map[string]bool{"alpha": true, "beta": true}, outcomes)
	want := "history archive failed for 3 export(s):\nalpha dolt_log: alpha refused\nalpha events: events refused\nbeta dolt_log: beta refused"
	if err == nil || err.Error() != want {
		t.Errorf("archiveStepFailure = %v, want %q", err, want)
	}
}

// TestReconcilerArchiveFailureNone pins the answers that are not a failure:
// archiving off, a clean run, and a database left behind with no error.
func TestReconcilerArchiveFailureNone(t *testing.T) {
	t.Parallel()
	off := map[string]archiveDatabaseOutcome{
		"gt": {commits: archiveExportOutcome{stop: archiveStopFailed, err: errors.New("history archiving is off")}},
	}
	clean := map[string]archiveDatabaseOutcome{
		"gt": {commits: archiveExportOutcome{stop: archiveStopShort}, events: archiveExportOutcome{stop: archiveStopShort}},
	}
	leftBehind := map[string]archiveDatabaseOutcome{
		"gt": {commits: archiveExportOutcome{stop: archiveStopBudget}, events: archiveExportOutcome{stop: archiveStopCapped}},
	}
	cases := []struct {
		name       string
		unarchived map[string]bool
		outcomes   map[string]archiveDatabaseOutcome
	}{
		{"archiving off", nil, off},
		{"clean run", map[string]bool{}, clean},
		{"left behind with no error", map[string]bool{"gt": true}, leftBehind},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := archiveStepFailure(tc.unarchived, tc.outcomes); err != nil {
				t.Errorf("archiveStepFailure = %v, want nil", err)
			}
		})
	}
}
