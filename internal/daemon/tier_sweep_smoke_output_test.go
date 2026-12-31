package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// TestSweepSmokeLogsAFailedLaunchesOutputTail pins the log a launch writes: the
// outcome line, then for a failed launch with step output one entry holding
// that output's last lines, trimmed to the log tail. A failed launch with no
// output, and started, busy and declined launches carrying output, write the
// outcome line alone (gt-gwis6l).
func TestSweepSmokeLogsAFailedLaunchesOutputTail(t *testing.T) {
	t.Parallel()
	line := func(i int) string { return fmt.Sprintf("clone: line %d", i) }
	failed := func(n int) tierSweepLaunch {
		var out strings.Builder
		for i := 1; i <= n; i++ {
			out.WriteString(line(i) + "\n")
		}
		return tierSweepLaunch{exitCode: -1, err: errors.New("the run did not start (exit 128)"), output: out.String()}
	}
	const failedLine = "failed (the run did not start (exit 128)); run removed"
	cases := []struct {
		name   string
		launch tierSweepLaunch
		lines  int    // the output's line count when its tail must be logged, 0 otherwise
		want   string // the outcome line after the run id
	}{
		{"short output is kept whole", failed(3), 3, failedLine},
		{"output longer than the tail keeps only its end", failed(tierSweepLogTailLines + 5), tierSweepLogTailLines + 5, failedLine},
		{"failed with no output", tierSweepLaunch{exitCode: -1, err: errors.New("the run did not start (exit 128)")}, 0, failedLine},
		{"started with output", tierSweepLaunch{exitCode: 0, output: "clone: done\n"}, 0, "started; run removed"},
		{"busy with output", tierSweepLaunch{exitCode: -1, err: &sweeprunner.ActiveJob{Name: "sweep-x"}, output: "job held\n"}, 0, "busy; run not removed"},
		{"declined with output", tierSweepLaunch{exitCode: -1, declined: true, output: "no room\n"}, 0, "declined; run removed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			next := tc.launch
			d, _, _, logs := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
			d.patrolConfig.Patrols.TierSweep.Runner = runnerTestConfig(t)
			d.patrolConfig.Patrols.TierSweep.Runner.Shell = true
			d.tierSweepSeams.localMainSHA = func(string) (string, error) { return runnerTestSHA, nil }
			d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, _ sweeprunner.Spec) tierSweepLaunch {
				next.stop = func() {}
				return next
			}
			runID := tierSweepRunnerRunID("gastown", runnerTestSHA, []string{"integration", "race"}) + "-smoke"
			logs.Reset()
			d.sweepSmokeLaunch(context.Background(), "gastown")
			want := "tier-sweep start-up launch smoke: gastown: run " + runID + " " + tc.want + "\n"
			if tc.lines > 0 {
				from := tc.lines - tierSweepLogTailLines + 1
				if from < 1 {
					from = 1
				}
				var tail []string
				for i := from; i <= tc.lines; i++ {
					tail = append(tail, line(i))
				}
				want += "tier-sweep start-up launch smoke: gastown: run " + runID + " failed; last lines:\n" + strings.Join(tail, "\n") + "\n"
			}
			if got := logs.String(); got != want {
				t.Errorf("log = %q, want %q", got, want)
			}
		})
	}
}
