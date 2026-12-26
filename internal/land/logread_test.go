package land

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// run41103Log is the abridged log of agentlab run 30306's failing job 41103,
// the red job the log readers are pinned to (gt-7sgyjz).
const run41103Log = `2026-12-10T17:20:54.1870908Z ok  	github.com/sloanahrens/agent-lab/internal/eval/omrun	0.079s
2026-12-10T17:20:54.1870968Z --- FAIL: TestHarnessErrorLetsInFlightFinish (0.01s)
2026-12-10T17:20:54.1871050Z     runner_test.go:443: in-flight case did not finish: {Ran:14 Skipped:0 Errored:0}
2026-12-10T17:20:54.1871115Z FAIL
2026-12-10T17:20:54.1871149Z FAIL	github.com/sloanahrens/agent-lab/internal/eval/runner	0.103s
2026-12-10T17:20:54.1871184Z ok  	github.com/sloanahrens/agent-lab/internal/eval/score	0.009s
2026-12-10T17:20:54.8583484Z FAIL
2026-12-10T17:20:54.8680713Z make: *** [Makefile:5: test] Error 1
`

// PackagesFromLog names each package a job log reported, in log order: the
// bare FAIL lines name no package and are skipped (gt-7sgyjz).
func TestPackagesFromLog(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		log  string
		want []PackageResult
	}{
		{"run 41103", run41103Log, []PackageResult{
			{Package: "github.com/sloanahrens/agent-lab/internal/eval/omrun", Passed: true, Elapsed: 79 * time.Millisecond, Timed: true},
			{Package: "github.com/sloanahrens/agent-lab/internal/eval/runner", Passed: false, Elapsed: 103 * time.Millisecond, Timed: true},
			{Package: "github.com/sloanahrens/agent-lab/internal/eval/score", Passed: true, Elapsed: 9 * time.Millisecond, Timed: true},
		}},
		{"empty log", "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := PackagesFromLog(tt.log); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("PackagesFromLog = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestFailureExcerptExported: FailureExcerpt returns the failing test's block
// from a log that has one, and the last lines from a log that has none.
func TestFailureExcerptExported(t *testing.T) {
	t.Parallel()
	if got := FailureExcerpt(run41103Log, 40); !strings.Contains(got, "--- FAIL: TestHarnessErrorLetsInFlightFinish (0.01s)") ||
		strings.Contains(got, "2026-12-10T") {
		t.Errorf("FailureExcerpt = %q, want the failing test's block without timestamps", got)
	}
	if got, want := FailureExcerpt("one\ntwo\nthree\nfour\n", 2), "three\nfour\n"; got != want {
		t.Errorf("FailureExcerpt = %q, want the last lines %q", got, want)
	}
}

// FailureExcerptFromLog keeps the failing test and the lines go test printed
// under it, with no timestamp prefix (gt-7sgyjz).
func TestFailureExcerptFromLog(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, log string
		wantEmpty bool
	}{{"run 41103", run41103Log, false}, {"empty log", "", true}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := FailureExcerptFromLog(tt.log, 40)
			if tt.wantEmpty {
				if got != "" {
					t.Errorf("FailureExcerptFromLog = %q, want empty", got)
				}
				return
			}
			want := "--- FAIL: TestHarnessErrorLetsInFlightFinish (0.01s)\n    runner_test.go:443: in-flight case did not finish: {Ran:14 Skipped:0 Errored:0}"
			if !strings.Contains(got, want) {
				t.Errorf("FailureExcerptFromLog does not hold the failing test and its output line:\n%s", got)
			}
			if strings.Contains(got, "2026-12-10T") {
				t.Errorf("FailureExcerptFromLog keeps a timestamp prefix:\n%s", got)
			}
		})
	}
}
