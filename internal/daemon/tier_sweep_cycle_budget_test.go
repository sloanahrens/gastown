package daemon

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// TestTierSweepCycleBudget: a gastown cycle runs the daily budget stage after its record is written; RED changes nothing (hq-jk295).
func TestTierSweepCycleBudget(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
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
		cycle := d.startDogCycle("tier_sweep")
		defer cycle.close()
		if !d.runTierSweepRig(context.Background(), cycle, "gastown", now) {
			t.Fatal("the cycle deferred; every stage ran")
		}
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
	if rec := red.budget; !rec.At.Equal(now) || rec.SHA != runnerTestSHA || (rec.Unreadable == "" && len(rec.Over) == 0) {
		t.Errorf("budget record after a RED stage = %+v, want a RED record at %v for %s", rec, now, runnerTestSHA)
	}
	if !reflect.DeepEqual(red.state, notDue.state) || red.state.LastGreenSHA != runnerTestSHA {
		t.Errorf("sweep record after a RED stage = %+v (green sha %q), want the not-due cycle's %+v at %s", red.state, red.state.LastGreenSHA, notDue.state, runnerTestSHA)
	}
	if !reflect.DeepEqual(red.beads, notDue.beads) {
		t.Errorf("bead store after a RED budget stage = %+v, want the not-due cycle's %+v", red.beads, notDue.beads)
	}
}
