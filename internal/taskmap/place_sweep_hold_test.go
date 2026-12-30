package taskmap

import (
	"strings"
	"testing"
)

// TestSweepHoldTaskEntrySaysTheSweepObeysTheHold pins the sweep hold Use to
// the daemon's behavior: while a hold is set the daemon's tier sweep starts no
// cycle, and a running one is not stopped.
func TestSweepHoldTaskEntrySaysTheSweepObeysTheHold(t *testing.T) {
	t.Parallel()

	e, ok := Lookup("sweep hold")
	if !ok {
		t.Fatal("Lookup(sweep hold) found no entry")
	}
	want := "While the hold is set the daemon starts no sweep cycle; a running one finishes."
	if !strings.Contains(e.Use, want) {
		t.Errorf("sweep hold Use = %q, want it to contain %q", e.Use, want)
	}
	if strings.Contains(e.Use, "does not read the hold") {
		t.Errorf("sweep hold Use = %q; it still says the daemon does not read the hold", e.Use)
	}
}
