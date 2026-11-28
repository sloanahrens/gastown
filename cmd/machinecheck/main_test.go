package main

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil"
)

// The command runs the built gt in a temp town; the hermetic harness keeps the test binary off the
// live town's state, as every package that can reach it must.
func TestMain(m *testing.M) {
	os.Exit(testutil.HermeticMain(m))
}

// TestJudgeSkipsWhatItCannotJudge: a run that times out or exits non-zero is skipped with its reason,
// and its stdout is not judged, since it is error text (gt-keakj).
func TestJudgeSkipsWhatItCannotJudge(t *testing.T) {
	t.Parallel()
	notice := []byte("note: rebuilding\n{}\n")
	if got := judge("json", 0, true, notice); got.skip != "timed out" || got.err != nil {
		t.Errorf("a timed-out run = %+v, want skipped as timed out", got)
	}
	if got := judge("json", 2, false, notice); got.skip != "exited 2" || got.err != nil {
		t.Errorf("a non-zero run = %+v, want skipped as exited 2 with its stdout not judged", got)
	}
}

// TestJudgeFailsAStdoutProblemOnACleanRun: a run that exits zero is judged: a notice on --json stdout
// fails it, JSON-only and empty pass (gt-keakj).
func TestJudgeFailsAStdoutProblemOnACleanRun(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mode   string
		stdout string
		fails  bool
	}{
		{"json only", "json", `{"ok":true}`, false},
		{"json with a notice", "json", "note: x\n{}\n", true},
		{"quiet empty", "quiet", "", false},
		{"quiet with output", "quiet", "done\n", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := judge(tc.mode, 0, false, []byte(tc.stdout))
			if (got.err != nil) != tc.fails || got.skip != "" {
				t.Errorf("judge(%s, %q) = %+v, want a failure: %v", tc.mode, tc.stdout, got, tc.fails)
			}
		})
	}
}

// TestJudgedRunPrintsByName: a judged run is printed with its command and mode, so it sits beside
// the skipped runs (gt-674he8).
func TestJudgedRunPrintsByName(t *testing.T) {
	t.Parallel()
	if got, want := judgedLine("gt status --json"), "machinecheck: ok gt status --json"; got != want {
		t.Errorf("judged run printed %q, want %q", got, want)
	}
}

// TestVerdictFailsBelowTheFloor: fewer judged runs than the floor fail naming judged and floor, the
// floor passes, and a failed run still fails (gt-674he8).
func TestVerdictFailsBelowTheFloor(t *testing.T) {
	t.Parallel()
	below := verdict(judgedFloor-1, 0)
	if below == nil || !strings.Contains(below.Error(), strconv.Itoa(judgedFloor-1)) || !strings.Contains(below.Error(), strconv.Itoa(judgedFloor)) {
		t.Errorf("verdict below the floor = %v, want it naming %d judged and floor %d", below, judgedFloor-1, judgedFloor)
	}
	for _, tc := range []struct {
		judged, failed int
		fails          bool
	}{{judgedFloor, 0, false}, {judgedFloor, 1, true}, {0, 0, true}} {
		if err := verdict(tc.judged, tc.failed); (err != nil) != tc.fails {
			t.Errorf("verdict(%d, %d) = %v, want error: %v", tc.judged, tc.failed, err, tc.fails)
		}
	}
}
