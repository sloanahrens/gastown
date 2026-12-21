package daemon

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

func TestSweepRunKeepName(t *testing.T) {
	t.Parallel()
	if got, want := sweepRunKeepName("abc123", time.Unix(1797000000, 0)), "abc123-red1797000000"; got != want {
		t.Errorf("sweepRunKeepName = %q, want %q", got, want)
	}
}

func TestResultHasRed(t *testing.T) {
	t.Parallel()
	const green = "tier-sweep: integration GREEN passed=66 failed=0 skipped=2 (logs /out/logs) in 5m2s"
	const red = "tier-sweep: race RED passed=3 failed=1 skipped=0 failed: ./internal/cmd (logs /out/logs) in 2m1s"
	tiers := func(summaries ...string) sweeprunner.Result {
		var res sweeprunner.Result
		for _, s := range summaries {
			res.Tiers = append(res.Tiers, sweeprunner.Tier{Tier: "tier", Summary: s})
		}
		return res
	}
	for _, tc := range []struct {
		name string
		res  sweeprunner.Result
		want bool
	}{
		{"red only", tiers(red), true},
		{"green only", tiers(green), false},
		{"one of each", tiers(green, red), true},
		{"no tiers", sweeprunner.Result{}, false},
		{"unparsable summary", tiers("tier-sweep: race garbled"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := resultHasRed(tc.res); got != tc.want {
				t.Errorf("resultHasRed = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestTierSweepKeepRedRun(t *testing.T) {
	t.Parallel()
	finished := time.Unix(1797000000, 0)

	t.Run("red run moves to the kept name", func(t *testing.T) {
		t.Parallel()
		d, spec, _, logs := runnerLauncher(t, &runnerFakeCmds{})
		var moved []string
		d.tierSweepKeepRedRun(spec, runnerTestResult(spec, finished), func(from, to string) error {
			moved = append(moved, from, to)
			return nil
		})
		wantTo := filepath.Join(filepath.Dir(spec.OutDir), sweepRunKeepName(spec.RunID, finished))
		if !slices.Equal(moved, []string{spec.OutDir, wantTo}) {
			t.Fatalf("moves = %q, want %q to %q", moved, spec.OutDir, wantTo)
		}
		if want := "kept the RED run for " + shortSHA(spec.SHA) + " at " + wantTo; !strings.Contains(logs.String(), want) {
			t.Errorf("log does not hold %q:\n%s", want, logs.String())
		}
	})

	t.Run("green run is left alone", func(t *testing.T) {
		t.Parallel()
		d, spec, _, logs := runnerLauncher(t, &runnerFakeCmds{})
		res := runnerTestResult(spec, finished)
		res.Tiers = res.Tiers[:1]
		d.tierSweepKeepRedRun(spec, res, func(from, to string) error {
			t.Errorf("a GREEN run was moved to %q", to)
			return nil
		})
		if strings.Contains(logs.String(), "RED run") {
			t.Errorf("a GREEN run logged a keep:\n%s", logs.String())
		}
	})

	t.Run("failed move is logged and returns", func(t *testing.T) {
		t.Parallel()
		d, spec, _, logs := runnerLauncher(t, &runnerFakeCmds{})
		moves := 0
		d.tierSweepKeepRedRun(spec, runnerTestResult(spec, finished), func(from, to string) error {
			moves++
			return errors.New("rename refused")
		})
		if want := "keeping the RED run for " + shortSHA(spec.SHA) + " failed: rename refused"; moves != 1 || !strings.Contains(logs.String(), want) {
			t.Errorf("moves = %d, want 1; log does not hold %q:\n%s", moves, want, logs.String())
		}
	})
}
