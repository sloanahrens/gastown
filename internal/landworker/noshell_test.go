package landworker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestRedMainIgnoresARecordedShellFailureList: a red run recorded before the
// shell tier was retired carries a ShellFailures list. The key is ignored, so
// the red names no script and is reverted like any red that names no unit,
// even though the landing changed no file that script could read.
func TestRedMainIgnoresARecordedShellFailureList(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	h.changed = []string{"docs/reference.md"}
	var res PostLandResult
	if err := json.Unmarshal([]byte(`{"ExitCode":1,"Tail":"FAIL","ShellFailures":["a_test.sh"]}`), &res); err != nil {
		t.Fatalf("recorded result did not decode: %v", err)
	}
	h.r.Red(context.Background(), "make test-slow", PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"}, res)

	if len(h.reverts) != 1 || len(h.revertBeads(t)) != 1 {
		t.Fatalf("reverts %v, beads %+v; want the unnamed failure reverted", h.reverts, h.revertBeads(t))
	}
	if s := h.lastStatus(); strings.Contains(s, "a_test.sh") {
		t.Fatalf("status %q blames the script in the recorded list", s)
	}
}
