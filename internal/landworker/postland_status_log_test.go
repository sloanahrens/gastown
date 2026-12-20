package landworker

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// redStatusLog is run 30306's failing job 41103 log, abridged to the lines that
// name the failed test and the package it was in (gt-9jgomf).
const redStatusLog = `2026-12-10T17:20:54.1870968Z --- FAIL: TestHarnessErrorLetsInFlightFinish (0.01s)
2026-12-10T17:20:54.1871050Z     runner_test.go:443: in-flight case did not finish: {Ran:14 Skipped:0 Errored:0}
2026-12-10T17:20:54.1871115Z FAIL
2026-12-10T17:20:54.1871149Z FAIL	github.com/sloanahrens/agent-lab/internal/eval/runner	0.103s
`

// redStatusLogNoPackage is the same job log before go test printed the failing
// package's summary line: a failing test is named, no package is.
const redStatusLogNoPackage = `2026-12-10T17:20:54.1870968Z --- FAIL: TestHarnessErrorLetsInFlightFinish (0.01s)
2026-12-10T17:20:54.1871050Z     runner_test.go:443: in-flight case did not finish: {Ran:14 Skipped:0 Errored:0}
2026-12-10T17:20:54.1871115Z FAIL
`

const (
	redStatusPackage = "github.com/sloanahrens/agent-lab/internal/eval/runner"
	// redStatusDescription is what a bare red status's description reads as.
	redStatusDescription = `the "ci / post-land (push)" status is failure`
)

// TestPostLandStatusRedNamesFailingPackage: a red status whose failed job's log
// can be read names the package that failed, so its bead is that package's and
// carries the failing test; when the log names no package, cannot be read, or
// is not wired, the old "(no Go package named)" bead is filed. Nothing is
// rerun or reverted: with no post_land_command there is no command to rerun
// (gt-9jgomf).
func TestPostLandStatusRedNamesFailingPackage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		seam      bool
		log       string
		err       error
		wantTitle string
		wantBody  []string
		wantGone  []string
	}{
		{"log read", true, redStatusLog, nil, RedMainTitle("gastown", redStatusPackage),
			[]string{"The post-land status", redStatusPackage + " as FAIL", "--- FAIL: TestHarnessErrorLetsInFlightFinish", "runner_test.go:443: in-flight case did not finish"}, nil},
		{"log read fails", true, "", errors.New("reading job 41103's log: connection reset"),
			RedMainTitle("gastown", redMainNoPackage), []string{"reading job 41103's log: connection reset"}, nil},
		{"no seam", false, "", nil, RedMainTitle("gastown", redMainNoPackage), []string{redStatusDescription}, nil},
		{"log names no package", true, redStatusLogNoPackage, nil, RedMainTitle("gastown", redMainNoPackage),
			[]string{"--- FAIL: TestHarnessErrorLetsInFlightFinish", "runner_test.go:443: in-flight case did not finish"}, []string{redStatusDescription}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := newOrderedStatus(t, "", redSHA)
			o.r.Rerun = func(context.Context, string, string, PostLand) PostLandResult {
				t.Error("the red-main owner reran a package for a status with no post_land_command")
				return PostLandResult{}
			}
			var reads int
			if tc.seam {
				o.run.FailureLog = func(context.Context, PostLand) (string, error) {
					reads++
					return tc.log, tc.err
				}
			}
			o.status(redSHA, red())
			o.run.Trigger(ctx, landOf("gt-cul", redSHA))
			o.poll(ctx)

			open := o.open(t)
			is, ok := open[tc.wantTitle]
			if len(open) != 1 || !ok {
				t.Fatalf("open red-main beads %v, want one titled %q", open, tc.wantTitle)
			}
			for _, want := range tc.wantBody {
				if !strings.Contains(is.Description, want) {
					t.Errorf("bead description does not hold %q:\n%s", want, is.Description)
				}
			}
			for _, gone := range tc.wantGone {
				if strings.Contains(is.Description, gone) {
					t.Errorf("bead description holds the one-line description %q, want the log excerpt", gone)
				}
			}
			if len(o.runCalls) != 0 || len(o.reverts) != 0 || len(o.revertBeads(t)) != 0 {
				t.Errorf("ran %v and built reverts %v %v for a status with no post_land_command", o.runCalls, o.reverts, o.revertBeads(t))
			}
			if s := o.lastStatus(); !strings.Contains(s, "no revert: no post_land_command") {
				t.Errorf("status %q, want it to say no revert and why", s)
			}
			want := 0
			if tc.seam {
				want = 1
			}
			if reads != want {
				t.Errorf("FailureLog read %d times, want %d", reads, want)
			}
		})
	}
}

const redStatusInfraLog = `2026-12-20T01:05:04.7947958Z unable to fetch container logs: Cannot connect to the Docker daemon at tcp://127.0.0.1:2376. Is the docker daemon running?
2026-12-20T01:05:15.5821917Z Error occurred running finally: Error occurred running finally: failed to create exec: Cannot connect to the Docker daemon at tcp://127.0.0.1:2376. Is the docker daemon running?
`
const redStatusInfraReason = "the runner lost its docker daemon (the job log's runner lines say it cannot connect)"

// redStatusPytestLog is a pytest run's failure summary lines followed by the
// runner's lost-daemon lines.
const redStatusPytestLog = `2026-12-20T01:05:00.0000000Z FAILED tests/unit/test_x.py::test_y - AssertionError
2026-12-20T01:05:01.0000000Z 1 failed, 429 passed in 118.20s
`

// TestPostLandStatusInfraRed: a runner lost-daemon log goes to OnInfra and comments once; nil OnInfra, test failures (Go or pytest) and a log holding both go to OnRed (gt-768r3z, gt-xquntg).
func TestPostLandStatusInfraRed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name, log, wantTitle, wantInfra string
		onInfra                         bool
	}{
		{"runner died", redStatusInfraLog, "", redStatusInfraReason, true},
		{"runner died, no OnInfra", redStatusInfraLog, RedMainTitle("gastown", redMainNoPackage), "", false},
		{"test failures", redStatusLog, RedMainTitle("gastown", redStatusPackage), "", true},
		{"runner died and test failures", redStatusInfraLog + redStatusLog, RedMainTitle("gastown", redStatusPackage), "", true},
		{"runner died and a failing test", redStatusInfraLog + redStatusLogNoPackage, RedMainTitle("gastown", redMainNoPackage), "", true},
		{"pytest failures then runner died", redStatusPytestLog + redStatusInfraLog, RedMainTitle("gastown", redMainNoPackage), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := newOrderedStatus(t, "", redSHA)
			o.run.FailureLog = func(context.Context, PostLand) (string, error) { return tc.log, nil }
			var infras []string
			if tc.onInfra {
				o.run.OnInfra = func(_ context.Context, _ string, pl PostLand, reason string) {
					infras = append(infras, pl.Commit+" "+reason)
				}
			}
			o.status(redSHA, red())
			o.run.Trigger(ctx, landOf("gt-cul", redSHA))
			o.poll(ctx)
			_, reds := o.counts()
			open := o.open(t)
			if tc.wantInfra == "" {
				if len(infras) != 0 || reds != 1 || len(open) != 1 || open[tc.wantTitle] == nil {
					t.Errorf("OnInfra calls %q, OnRed %d times, open beads %v; want one red-main bead %q", infras, reds, open, tc.wantTitle)
				}
				return
			}
			cs, err := o.bd.Comments("gt-cul")
			if err != nil {
				t.Fatal(err)
			}
			if want := "post-landing status at " + redSHA + " is red but the run died, not a test: " + tc.wantInfra; len(infras) != 1 || infras[0] != redSHA+" "+tc.wantInfra || reds != 0 || len(open) != 0 || len(cs) != 1 || cs[0].Text != want {
				t.Errorf("OnInfra calls %q, OnRed %d times, open beads %v, comments %+v; want one OnInfra, no red-main bead, one comment %q", infras, reds, open, cs, want)
			}
		})
	}
}
