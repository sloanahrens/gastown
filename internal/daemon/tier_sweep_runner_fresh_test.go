package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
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
	d.tierSweepSeams.keepRunDir = func(string, string) error { return nil }
	if err := os.MkdirAll(spec.OutDir, 0o700); err != nil {
		t.Fatalf("creating the run's output directory: %v", err)
	}
	if err := sweeprunner.Write(spec.OutDir, runnerTestResult(spec, now.Add(-time.Hour))); err != nil {
		t.Fatalf("writing the stale result: %v", err)
	}
	return d, spec, st, cmds
}

// freshRunLaunch counts a launch and writes the fresh result, which finishes RED at now.
func freshRunLaunch(t *testing.T, now time.Time, launches *int) func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
	return func(_ context.Context, _ tierSweepStage, s sweeprunner.Spec) tierSweepLaunch {
		*launches++
		if err := sweeprunner.Write(s.OutDir, runnerTestResult(s, now)); err != nil {
			t.Errorf("the fresh run writing its result: %v", err)
		}
		return tierSweepLaunch{exitCode: 0}
	}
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
	t.Run("a stale RED result is kept under its -red name before the reset", func(t *testing.T) {
		t.Parallel()
		d, spec, st, cmds := freshRunner(t, now)
		var stopped, reset bool
		cmds.answer = func([]string) ([]byte, []byte, error) { stopped = true; return nil, nil, nil }
		var kept []string
		d.tierSweepSeams.keepRunDir = func(from, to string) error {
			if from != spec.OutDir || !stopped || reset {
				t.Error("the RED run was not kept between the teardown and the reset")
			}
			kept = append(kept, to)
			return nil
		}
		d.tierSweepSeams.resetRunDir = func(dir string) error { reset = true; return os.Remove(filepath.Join(dir, "result.json")) }
		var launches int
		d.tierSweepSeams.launch = freshRunLaunch(t, now, &launches)
		got := d.tierSweepRunRunner(context.Background(), st, spec)
		if unix := strconv.FormatInt(now.Add(-time.Hour).Unix(), 10); len(kept) != 1 || !strings.HasSuffix(kept[0], "-red"+unix) || launches != 1 || !got.ran || got.exitCode != tierSweepRedExit || !strings.Contains(got.output, "finished at "+now.Format(time.RFC3339)) {
			t.Fatalf("kept = %q, launches = %d, stage = %+v; want one move to a -red name and the rerun folded", kept, launches, got)
		}
	})
	t.Run("a stale GREEN result is reset without being kept", func(t *testing.T) {
		t.Parallel()
		d, spec, st, _ := freshRunner(t, now)
		green := runnerTestResult(spec, now.Add(-time.Hour))
		green.Tiers[1].Summary = "tier-sweep: race GREEN passed=3 failed=0 skipped=0 (logs /out/logs) in 2m1s"
		if err := sweeprunner.Write(spec.OutDir, green); err != nil {
			t.Fatal(err)
		}
		d.tierSweepSeams.keepRunDir = func(string, string) error { t.Error("a stale GREEN result was kept"); return nil }
		d.tierSweepSeams.resetRunDir = func(dir string) error { return os.Remove(filepath.Join(dir, "result.json")) }
		var launches int
		d.tierSweepSeams.launch = freshRunLaunch(t, now, &launches)
		if got := d.tierSweepRunRunner(context.Background(), st, spec); launches != 1 || !got.ran {
			t.Fatalf("launches = %d, stage = %+v; want the rerun launched once", launches, got)
		}
	})
	t.Run("a failed keep does not stop the rerun", func(t *testing.T) {
		t.Parallel()
		d, spec, st, _ := freshRunner(t, now)
		var keeps int
		d.tierSweepSeams.keepRunDir = func(string, string) error { keeps++; return errors.New("rename denied") }
		d.tierSweepSeams.resetRunDir = func(dir string) error { return os.Remove(filepath.Join(dir, "result.json")) }
		var launches int
		d.tierSweepSeams.launch = freshRunLaunch(t, now, &launches)
		got := d.tierSweepRunRunner(context.Background(), st, spec)
		if keeps != 1 || launches != 1 || !got.ran || got.exitCode != tierSweepRedExit || !strings.Contains(got.output, "finished at "+now.Format(time.RFC3339)) {
			t.Fatalf("keeps = %d, launches = %d, stage = %+v; want one failed keep and the rerun folded", keeps, launches, got)
		}
	})
}
