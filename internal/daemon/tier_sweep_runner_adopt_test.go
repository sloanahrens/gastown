package daemon

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// TestTierSweepRunnerAdoptZero: a stage with no freshAfter adopts a finished
// result already in the run's directory and never calls the launch seam
// (gt-pyi532).
func TestTierSweepRunnerAdoptZero(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, spec, st, _ := runnerLauncher(t, &runnerFakeCmds{})
	if err := os.MkdirAll(spec.OutDir, 0o700); err != nil {
		t.Fatalf("creating the run's output directory: %v", err)
	}
	finished := now.Add(-time.Hour)
	if err := sweeprunner.Write(spec.OutDir, runnerTestResult(spec, finished)); err != nil {
		t.Fatalf("writing the finished result: %v", err)
	}
	var launches int
	d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
		launches++
		return tierSweepLaunch{exitCode: 0}
	}
	got := d.tierSweepRunRunner(context.Background(), st, spec)
	if launches != 0 || !got.ran || !strings.Contains(got.output, "finished at "+finished.Format(time.RFC3339)) {
		t.Errorf("launches = %d, stage = %+v; want no launch and the finished result folded", launches, got)
	}
}

// TestTierSweepRunnerAdoptNewer: a finished result newer than the stage's
// freshAfter is adopted, and the launch seam is never called (gt-pyi532).
func TestTierSweepRunnerAdoptNewer(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, spec, st, _ := runnerLauncher(t, &runnerFakeCmds{})
	st.freshAfter = now.Add(-30 * time.Minute)
	if err := os.MkdirAll(spec.OutDir, 0o700); err != nil {
		t.Fatalf("creating the run's output directory: %v", err)
	}
	if err := sweeprunner.Write(spec.OutDir, runnerTestResult(spec, now)); err != nil {
		t.Fatalf("writing the finished result: %v", err)
	}
	var launches int
	d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
		launches++
		return tierSweepLaunch{exitCode: 0}
	}
	got := d.tierSweepRunRunner(context.Background(), st, spec)
	if launches != 0 || !got.ran || !strings.Contains(got.output, "finished at "+now.Format(time.RFC3339)) {
		t.Errorf("launches = %d, stage = %+v; want no launch and the newer result folded", launches, got)
	}
}
