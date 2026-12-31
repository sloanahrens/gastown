package landworker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// noShellSummary is the shell tier's red summary line as the post-land run
// prints it. Red reads only the Go packages a run names, so a run whose output
// holds this line and no Go failure must blame no script and revert as any
// unnamed failure does.
const noShellSummary = "tier-sweep: shell RED passed=5 failed=1 skipped=0 failed: scripts/test-makefile.sh (logs /tmp/tier-sweep.aB12) in 2m14s\n"

// TestRedMainBlamesNoScriptForAShellSummary: a red run whose output holds a
// shell summary line and names no Go package reports no script in its status,
// even when the landing changed that script's path, and reverts the landing
// as it does for any red that names no unit.
func TestRedMainBlamesNoScriptForAShellSummary(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	h.changed = []string{"scripts/test-makefile.sh"}
	h.r.Red(context.Background(), "bash scripts/post-land-shell.sh", PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"},
		PostLandResult{ExitCode: 1, Tail: noShellSummary})

	if s := h.lastStatus(); strings.Contains(s, "scripts/test-makefile.sh") || strings.Contains(s, "shell-tier input") {
		t.Fatalf("status %q blames a script the run named only in its shell summary", s)
	}
	if len(h.reverts) != 1 || len(h.revertBeads(t)) != 1 {
		t.Fatalf("reverts %v, beads %+v; want the unnamed failure reverted", h.reverts, h.revertBeads(t))
	}
}

// TestRecordedShellFailuresStillDecode: a red run recorded before the shell
// tier was retired carries a ShellFailures key. It still decodes and the key is
// ignored, so the history replays: a landing that changed no Go input is
// reverted as an unnamed failure, not held for the recorded script.
func TestRecordedShellFailuresStillDecode(t *testing.T) {
	t.Parallel()
	const recorded = `{"ExitCode":2,"Tail":"FAIL","ShellFailures":["scripts/a_test.sh"]}`
	var res PostLandResult
	if err := json.Unmarshal([]byte(recorded), &res); err != nil {
		t.Fatalf("recorded result %s did not decode: %v", recorded, err)
	}
	if res.ExitCode != 2 || res.Tail != "FAIL" {
		t.Fatalf("decoded %+v, want the recorded exit code and tail", res)
	}

	h := newRevertHarness(t, greenSHA)
	h.changed = []string{"docs/x.md"}
	h.r.Red(context.Background(), "bash scripts/post-land-shell.sh", PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"}, res)
	if len(h.reverts) != 1 || len(h.revertBeads(t)) != 1 {
		t.Fatalf("reverts %v, beads %+v; want the replayed red reverted", h.reverts, h.revertBeads(t))
	}
	if s := h.lastStatus(); strings.Contains(s, "scripts/a_test.sh") {
		t.Fatalf("status %q blames the script in the recorded result", s)
	}
}
