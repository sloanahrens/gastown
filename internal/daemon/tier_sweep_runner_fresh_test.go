package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// freshRunner is a daemon and stage whose run directory holds a result finished
// before the stage's freshAfter (gt-fmlzbk).
func freshRunner(t *testing.T, now time.Time) (*Daemon, sweeprunner.Spec, tierSweepStage, *runnerFakeCmds) {
	t.Helper()
	cmds := &runnerFakeCmds{}
	d, spec, st, _ := runnerLauncher(t, cmds)
	st.freshAfter = now.Add(-30 * time.Minute)
	if err := os.MkdirAll(spec.OutDir, 0o700); err != nil {
		t.Fatalf("creating the run's output directory: %v", err)
	}
	if err := sweeprunner.Write(spec.OutDir, runnerTestResult(spec, now.Add(-time.Hour))); err != nil {
		t.Fatalf("writing the stale result: %v", err)
	}
	return d, spec, st, cmds
}

// TestTierSweepRunnerFreshStaleLaunches: a result finished at or before the
// stage's freshAfter is not adopted. The run is taken down, its directory is
// reset, and the stage launches a fresh run whose result it folds. A reset that
// fails is RED and launches nothing (gt-fmlzbk).
func TestTierSweepRunnerFreshStaleLaunches(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	t.Run("a stale result is reset and a fresh run is launched and folded", func(t *testing.T) {
		t.Parallel()
		d, spec, st, cmds := freshRunner(t, now)
		var stopped bool
		cmds.answer = func([]string) ([]byte, []byte, error) { stopped = true; return nil, nil, nil }
		d.tierSweepSeams.resetRunDir = func(dir string) error {
			if !stopped {
				t.Error("the run was reset before it was taken down")
			}
			return os.Remove(filepath.Join(dir, "result.json"))
		}
		var launches int
		d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, s sweeprunner.Spec) tierSweepLaunch {
			launches++
			if err := sweeprunner.Write(s.OutDir, runnerTestResult(s, now)); err != nil {
				t.Errorf("the fresh run writing its result: %v", err)
			}
			return tierSweepLaunch{exitCode: 0}
		}
		got := d.tierSweepRunRunner(context.Background(), st, spec)
		if launches != 1 || !got.ran || got.exitCode != tierSweepRedExit || !strings.Contains(got.output, "finished at "+now.Format(time.RFC3339)) {
			t.Fatalf("launches = %d, stage = %+v; want one launch folding the fresh result", launches, got)
		}
	})
	t.Run("a failed reset is RED and launches nothing", func(t *testing.T) {
		t.Parallel()
		d, spec, st, _ := freshRunner(t, now)
		errBoom := errors.New("boom")
		d.tierSweepSeams.resetRunDir = func(string) error { return errBoom }
		d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
			t.Error("the stage launched after a failed reset")
			return tierSweepLaunch{}
		}
		got := d.tierSweepRunRunner(context.Background(), st, spec)
		if !got.ran || got.reason != tierSweepRunnerNoResult || got.exitCode != -1 || !strings.Contains(got.output, errBoom.Error()) {
			t.Errorf("stage = %+v, want RED with the reset's error", got)
		}
	})
}
