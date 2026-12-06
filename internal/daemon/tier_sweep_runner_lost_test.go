package daemon

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// runnerLostRun is a Kubernetes daemon whose adopted run's ended Job copies
// nothing home: the lost run a restart leaves behind.
func runnerLostRun(t *testing.T, now time.Time) (*Daemon, sweeprunner.Spec, tierSweepStage, *runnerFakeCmds) {
	t.Helper()
	d, spec, st := runnerKubernetesDaemon(t, now)
	d.tierSweepSeams.runnerImageFile = t.TempDir() + "/polecat-image"
	if err := os.MkdirAll(spec.OutDir, 0o700); err != nil {
		t.Fatalf("creating the run's output directory: %v", err)
	}
	if err := tierSweepWriteRunnerRecord(spec.OutDir, tierSweepRunnerRecord{RunID: spec.RunID, Started: now}); err != nil {
		t.Fatalf("writing the run's launch record: %v", err)
	}
	result := runnerTestResult(spec, now)
	cmds := &runnerFakeCmds{answer: (&runnerCluster{t: t, status: "Failed", result: &result, skipWrite: true}).answer}
	d.execCmd = cmds.run
	return d, spec, st, cmds
}

// runnerFreshRun is a Kubernetes daemon whose own run's copy steps succeed and
// write nothing home, with no launch record: the run it launches leaves no result.
func runnerFreshRun(t *testing.T, now time.Time) (*Daemon, sweeprunner.Spec, tierSweepStage, *runnerFakeCmds) {
	t.Helper()
	d, spec, st := runnerKubernetesDaemon(t, now)
	d.tierSweepSeams.runnerImageFile = t.TempDir() + "/polecat-image"
	result := runnerTestResult(spec, now)
	cmds := &runnerFakeCmds{answer: (&runnerCluster{t: t, status: "Failed", result: &result, skipWrite: true}).answer}
	d.execCmd = cmds.run
	return d, spec, st, cmds
}

// TestTierSweepRunnerLostRunRelaunches: an adopted run whose ended Job leaves
// no result is launched once more and its fresh result folded; a failed drop is
// RED with its error and launches nothing; the relaunch never repeats, whether
// its own run leaves a result or not (gt-23heja).
func TestTierSweepRunnerLostRunRelaunches(t *testing.T) {
	t.Parallel()

	t.Run("an adopted run whose ended Job leaves no result is launched again", func(t *testing.T) {
		t.Parallel()
		now := atHour(time.Now(), 15)
		d, spec, st, cmds := runnerLostRun(t, now)
		fresh := runnerTestResult(spec, now)
		var launches int
		d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
			launches++
			if err := sweeprunner.Write(spec.OutDir, fresh); err != nil {
				t.Errorf("writing the relaunched result: %v", err)
			}
			return tierSweepLaunch{exitCode: 0}
		}
		stage := d.tierSweepRunRunner(context.Background(), st, spec)
		if launches != 1 {
			t.Errorf("launches = %d, want the lost run launched once more: %q", launches, cmds.ran)
		}
		if stage.reason != "" || !strings.Contains(stage.output, "integration GREEN passed=66") || !strings.Contains(stage.output, "race RED") {
			t.Errorf("stage = %+v, want the fresh result folded, not RED", stage)
		}
	})

	t.Run("a failed drop is RED with its error and launches nothing", func(t *testing.T) {
		t.Parallel()
		now := atHour(time.Now(), 15)
		d, spec, st, _ := runnerLostRun(t, now)
		errBoom := errors.New("boom")
		d.tierSweepSeams.resetRunDir = func(string) error { return errBoom }
		var launches int
		d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
			launches++
			return tierSweepLaunch{exitCode: 0}
		}
		stage := d.tierSweepRunRunner(context.Background(), st, spec)
		if stage.reason != tierSweepRunnerNoResult || stage.exitCode == 0 || !strings.Contains(stage.output, errBoom.Error()) {
			t.Errorf("stage = %+v, want RED carrying the failed drop %q", stage, errBoom)
		}
		if launches != 0 {
			t.Errorf("launches = %d after a failed drop, want none", launches)
		}
	})

	t.Run("a relaunched run that also leaves no result is RED and launches no more", func(t *testing.T) {
		t.Parallel()
		now := atHour(time.Now(), 15)
		d, spec, st, _ := runnerLostRun(t, now)
		var launches int
		d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
			launches++
			return tierSweepLaunch{exitCode: 0}
		}
		stage := d.tierSweepRunRunner(context.Background(), st, spec)
		if stage.reason != tierSweepRunnerNoResult || stage.exitCode == 0 {
			t.Errorf("stage = %+v, want RED with %q", stage, tierSweepRunnerNoResult)
		}
		if launches != 1 {
			t.Errorf("launches = %d, want the lost run relaunched once and not again", launches)
		}
	})

	t.Run("a run this stage launched that leaves no result is RED and is not launched again", func(t *testing.T) {
		t.Parallel()
		now := atHour(time.Now(), 15)
		d, spec, st, _ := runnerFreshRun(t, now)
		var launches int
		d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
			launches++
			return tierSweepLaunch{exitCode: 0}
		}
		stage := d.tierSweepRunRunner(context.Background(), st, spec)
		if stage.reason != tierSweepRunnerNoResult || stage.exitCode == 0 {
			t.Errorf("stage = %+v, want RED with %q", stage, tierSweepRunnerNoResult)
		}
		if launches != 1 {
			t.Errorf("launches = %d, want the stage's own run launched once, never again", launches)
		}
	})
}
