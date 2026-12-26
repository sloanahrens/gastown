package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// TestTierSweepCycleBudget: a gastown cycle launches the daily budget stage off
// the cycle after its record is written and does not await it; RED changes
// nothing (hq-jk295).
func TestTierSweepCycleBudget(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 26, 15, 0, 0, 0, time.UTC)
	const shell = "tier-sweep: shell GREEN passed=3 failed=0 skipped=0 (logs /tmp/tier-sweep.x)\n"
	type outcome struct {
		state      tierSweepState
		atStep     tierSweepState
		beads      tierSweepFakeBeads
		budget     tiersweep.BudgetRecord
		budgetRuns int
	}
	runCycle := func(t *testing.T, due bool) outcome {
		d, bd := runnerCycleDaemon(t, now, runnerTestConfig(t), shell)
		path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
		if !due {
			if err := tiersweep.WriteBudgetRecord(path, tiersweep.BudgetRecord{At: now, SHA: runnerTestSHA}); err != nil {
				t.Fatal(err)
			}
		}
		var out outcome
		d.tierSweepSeams.launch = func(_ context.Context, st tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
			tiers := []sweeprunner.Tier{
				{Tier: "integration", Summary: "tier-sweep: integration GREEN passed=66 failed=0 skipped=2 (logs /out/logs) in 5m2s"},
				{Tier: "race", Summary: "tier-sweep: race GREEN passed=3 failed=0 skipped=0 (logs /out/logs) in 2m1s"},
			}
			if slices.Contains(st.tiers, tiersweep.TierBudget) {
				out.budgetRuns++
				// The sweep record must already be on disk when the budget stage starts.
				out.atStep = tierSweepTestState(t, d, "gastown")
				tiers = []sweeprunner.Tier{{Tier: tiersweep.TierBudget, Summary: "tier-sweep: budget RED passed=0 failed=1 skipped=0 (logs /out/logs) in 1s"}}
			}
			r := sweeprunner.Result{Rig: spec.Rig, SHA: spec.SHA, Started: now, Finished: now,
				Runner: sweeprunner.Runner{Backend: "docker", Image: spec.Image, CPUs: spec.CPUs}, Tiers: tiers}
			if err := sweeprunner.Write(spec.OutDir, r); err != nil {
				t.Errorf("writing the fake result: %v", err)
			}
			return tierSweepLaunch{exitCode: 0}
		}
		started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var once sync.Once
		releaseBudget := func() { once.Do(func() { close(release) }) }
		defer releaseBudget()
		d.tierSweepSeams.budget = func(ctx context.Context, rig, sha string) {
			close(started)
			blockUntil(t, "the budget check's release", release)
			d.TierSweepBudgetStep(ctx, rig, sha)
			close(done)
		}
		cycle := d.startDogCycle("tier_sweep")
		defer cycle.close()
		ran := make(chan bool, 1)
		go func() { ran <- d.runTierSweepRig(context.Background(), cycle, "gastown", now) }()
		if !within(t, signalWait, "the sweep cycle", ran) {
			t.Fatal("the cycle deferred; every stage ran")
		}
		reached(t, "the budget check's start", started)
		// The cycle returned while the budget check is still blocked: it does not await it.
		releaseBudget()
		within(t, signalWait, "the budget check", done)
		rec, err := tiersweep.ReadBudgetRecord(path)
		if err != nil {
			t.Fatal(err)
		}
		out.state, out.beads, out.budget = tierSweepTestState(t, d, "gastown"), *bd, rec
		// Each cycle's own temp town and output root name its stage logs.
		for tier, ts := range out.state.Tiers {
			ts.Log, ts.LogDir = "", ""
			out.state.Tiers[tier] = ts
		}
		return out
	}
	notDue := runCycle(t, false)
	red := runCycle(t, true)
	if notDue.budgetRuns != 0 || red.budgetRuns != 1 || red.atStep.LastGreenSHA != runnerTestSHA || red.atStep.LastSHA != runnerTestSHA {
		t.Fatalf("budget stage launches: not due = %d, due = %d; record when it started = %+v", notDue.budgetRuns, red.budgetRuns, red.atStep)
	}
	if rec := red.budget; !rec.At.Equal(now) || rec.SHA != runnerTestSHA || rec.Unreadable == "" || len(rec.Over) != 0 {
		t.Errorf("budget record after a RED stage = %+v, want the unreadable RED record at %v for %s", rec, now, runnerTestSHA)
	}
	if !reflect.DeepEqual(red.state, notDue.state) || red.state.LastGreenSHA != runnerTestSHA {
		t.Errorf("sweep record after a RED stage = %+v (green sha %q), want the not-due cycle's %+v at %s", red.state, red.state.LastGreenSHA, notDue.state, runnerTestSHA)
	}
	if !reflect.DeepEqual(red.beads, notDue.beads) {
		t.Errorf("bead store after a RED budget stage = %+v, want the not-due cycle's %+v", red.beads, notDue.beads)
	}

	// A cycle that returns early without writing the record calls no budget check.
	d, _ := runnerCycleDaemon(t, now, runnerTestConfig(t), shell)
	d.patrolConfig.Patrols.TierSweep.Runner = nil
	var runs atomic.Int32
	d.tierSweepSeams.budget = func(context.Context, string, string) { runs.Add(1) }
	d.tierSweepSeams.worktree = func(context.Context, string, string, string) (func(), error) {
		return nil, errors.New("no tree")
	}
	cycle := d.startDogCycle("tier_sweep")
	defer cycle.close()
	if d.runTierSweepRig(context.Background(), cycle, "gastown", now) {
		t.Fatal("a cycle whose checkout failed reached a verdict")
	}
	path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
	if runs.Load() != 0 {
		t.Errorf("budget check called %d time(s) by a cycle that returned early without a record, want 0", runs.Load())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("budget record exists after an early return (err = %v), want none", err)
	}
}
