package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// TestTierSweepRunnerFreshResetFailsRed: a stale finished result whose reset
// fails is RED, names the reset error, launches nothing and folds no result
// (gt-rymtu8).
func TestTierSweepRunnerFreshResetFailsRed(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	errReset := errors.New("reset refused")
	run := func(t *testing.T) (tierSweepStageResult, int) {
		d, spec, st, _ := freshRunner(t, now)
		d.tierSweepSeams.resetRunDir = func(string) error { return errReset }
		var launches int
		d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
			launches++
			return tierSweepLaunch{exitCode: 0}
		}
		return d.tierSweepRunRunner(context.Background(), st, spec), launches
	}
	t.Run("the stage is RED with no result naming the reset error", func(t *testing.T) {
		t.Parallel()
		got, _ := run(t)
		if !got.ran || got.reason != tierSweepRunnerNoResult || got.exitCode != -1 || !strings.Contains(got.output, errReset.Error()) {
			t.Errorf("stage = %+v, want RED with reason %q, exit -1 and output naming %q", got, tierSweepRunnerNoResult, errReset.Error())
		}
	})
	t.Run("nothing is launched", func(t *testing.T) {
		t.Parallel()
		if _, launches := run(t); launches != 0 {
			t.Errorf("launches = %d after a failed reset, want 0", launches)
		}
	})
	t.Run("the stale result is not folded", func(t *testing.T) {
		t.Parallel()
		if got, _ := run(t); strings.Contains(got.output, "finished at ") {
			t.Errorf("output = %q folds the stale result, want none", got.output)
		}
	})
}
