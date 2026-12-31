package landworker

import (
	"context"
	"strings"
	"testing"
)

// noShellSummary is the shell tier's red summary line as the post-land run
// prints it. Red reads only the Go packages a run names, so a run whose output
// holds this line and no Go failure must blame no script.
const noShellSummary = "tier-sweep: shell RED passed=5 failed=1 skipped=0 failed: scripts/test-makefile.sh (logs /tmp/tier-sweep.aB12) in 2m14s\n"

// TestRedMainBlamesNoScriptForAShellSummary: a red run whose output holds a
// shell summary line and names no Go package reports no script in its status,
// even when the landing changed that script's path.
func TestRedMainBlamesNoScriptForAShellSummary(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	h.changed = []string{"scripts/test-makefile.sh"}
	h.r.Red(context.Background(), "bash scripts/post-land-shell.sh", PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"},
		PostLandResult{ExitCode: 1, Tail: noShellSummary})

	if s := h.lastStatus(); strings.Contains(s, "scripts/test-makefile.sh") || strings.Contains(s, "shell-tier input") {
		t.Fatalf("status %q blames a script the run named only in its shell summary", s)
	}
}
