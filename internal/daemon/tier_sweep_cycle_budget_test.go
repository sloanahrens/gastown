package daemon

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// budgetCycleDaemon is a runner-cycle daemon whose daily budget check runs for
// real through the test's launch seam, with a log the test may read beside the
// budget goroutine.
func budgetCycleDaemon(t *testing.T, now time.Time) (*Daemon, *tierSweepFakeBeads, *lockedBuffer) {
	t.Helper()
	d, bd := runnerCycleDaemon(t, now, runnerTestConfig(t), "tier-sweep: shell GREEN passed=3 failed=0 skipped=0 (logs /tmp/tier-sweep.x)\n")
	d.tierSweepSeams.budget = nil
	logged := &lockedBuffer{}
	d.logger = log.New(logged, "", 0)
	return d, bd, logged
}

// writeRunnerResult writes the result a fake runner launch would: integration
// and race GREEN, or the budget tier RED when budget is true.
func writeRunnerResult(t *testing.T, spec sweeprunner.Spec, now time.Time, budget bool) {
	t.Helper()
	tiers := []sweeprunner.Tier{
		{Tier: "integration", Summary: "tier-sweep: integration GREEN passed=66 failed=0 skipped=2 (logs /out/logs) in 5m2s"},
		{Tier: "race", Summary: "tier-sweep: race GREEN passed=3 failed=0 skipped=0 (logs /out/logs) in 2m1s"},
	}
	if budget {
		tiers = []sweeprunner.Tier{{Tier: tiersweep.TierBudget, Summary: "tier-sweep: budget RED passed=0 failed=1 skipped=0 (logs /out/logs) in 1s"}}
		// The budget check writes its own log beside the result; a RED with no
		// overrun line in it reads as the non-zero exit.
		writeBudgetLog(t, spec, "tier-sweep: budget RED passed=0 failed=1 skipped=0\n")
	}
	r := sweeprunner.Result{Rig: spec.Rig, SHA: spec.SHA, Started: now, Finished: now,
		Runner: sweeprunner.Runner{Backend: "docker", Image: spec.Image, CPUs: spec.CPUs}, Tiers: tiers}
	if err := sweeprunner.Write(spec.OutDir, r); err != nil {
		t.Errorf("writing the fake result: %v", err)
	}
}

// TestTierSweepCycleBudget: a gastown cycle runs the daily budget stage after
// its record is written and does not await it; RED changes nothing (hq-jk295).
func TestTierSweepCycleBudget(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 26, 15, 0, 0, 0, time.UTC)
	type outcome struct {
		state      tierSweepState
		atStep     tierSweepState
		beads      tierSweepFakeBeads
		budget     tiersweep.BudgetRecord
		budgetRuns int
	}
	runCycle := func(t *testing.T, due bool) outcome {
		d, bd, _ := budgetCycleDaemon(t, now)
		path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
		if !due {
			if err := tiersweep.WriteBudgetRecord(path, tiersweep.BudgetRecord{At: now, SHA: runnerTestSHA}); err != nil {
				t.Fatal(err)
			}
		}
		var out outcome
		d.tierSweepSeams.launch = func(_ context.Context, st tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
			budget := slices.Contains(st.tiers, tiersweep.TierBudget)
			if budget {
				out.budgetRuns++
				// The sweep record must already be on disk when the budget stage starts.
				if got, err := readTierSweepState(d.config.TownRoot, "gastown"); err != nil {
					t.Errorf("reading the sweep record at the budget stage: %v", err)
				} else {
					out.atStep = got
				}
			}
			writeRunnerResult(t, spec, now, budget)
			return tierSweepLaunch{exitCode: 0}
		}
		cycle := d.startDogCycle("tier_sweep")
		defer cycle.close()
		if !d.runTierSweepRig(context.Background(), cycle, "gastown", now) {
			t.Fatal("the cycle deferred; every stage ran")
		}
		within(t, signalWait, "the budget check", d.tierSweepBudgetCyclesDone())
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
	// The RED stage printed no overrun line, so its record carries no overruns
	// and names the non-zero exit with the first line of its failure excerpt.
	if want := []tiersweep.BudgetOver(nil); !reflect.DeepEqual(red.budget.Over, want) {
		t.Errorf("RED budget record Over = %+v, want %+v", red.budget.Over, want)
	}
	const wantUnreadable = "budget exited 1 with no overrun line; tier-sweep: budget RED passed=0 failed=1 skipped=0"
	if red.budget.Unreadable != wantUnreadable {
		t.Errorf("RED budget record Unreadable = %q, want %q", red.budget.Unreadable, wantUnreadable)
	}
	if red.budget.At != now || red.budget.SHA != runnerTestSHA {
		t.Errorf("RED budget record At = %s, SHA = %s; want at %s for %s", red.budget.At, red.budget.SHA, now, runnerTestSHA)
	}
	if !reflect.DeepEqual(red.state, notDue.state) || red.state.LastGreenSHA != runnerTestSHA {
		t.Errorf("sweep record after a RED stage = %+v (green sha %q), want the not-due cycle's %+v at %s", red.state, red.state.LastGreenSHA, notDue.state, runnerTestSHA)
	}
	if !reflect.DeepEqual(red.beads, notDue.beads) {
		t.Errorf("bead store after a RED budget stage = %+v, want the not-due cycle's %+v", red.beads, notDue.beads)
	}

	// A cycle that returns before writing its record (the worktree seam fails)
	// launches no budget stage, even while the check is due.
	d, _, _ := budgetCycleDaemon(t, now)
	var earlyRuns atomic.Int32
	d.tierSweepSeams.launch = func(_ context.Context, st tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
		if slices.Contains(st.tiers, tiersweep.TierBudget) {
			earlyRuns.Add(1)
		}
		return tierSweepLaunch{exitCode: 0}
	}
	d.tierSweepSeams.worktree = func(context.Context, string, string, string) (func(), error) {
		return nil, errors.New("no tree")
	}
	earlyPath := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
	if _, err := os.Stat(earlyPath); !os.IsNotExist(err) {
		t.Fatalf("budget record exists before the early-return cycle (err = %v), want the check due with none", err)
	}
	cycle := d.startDogCycle("tier_sweep")
	defer cycle.close()
	if d.runTierSweepRig(context.Background(), cycle, "gastown", now) {
		t.Fatal("a cycle whose checkout failed reached a verdict")
	}
	within(t, signalWait, "the budget check", d.tierSweepBudgetCyclesDone())
	if got := earlyRuns.Load(); got != 0 {
		t.Errorf("budget stage launched %d time(s) by a cycle that returned before writing its record, want 0", got)
	}
	if _, err := os.Stat(earlyPath); !os.IsNotExist(err) {
		t.Errorf("budget record exists after an early return (err = %v), want none", err)
	}
}

// TestTierSweepCycleBudgetDoesNotHold: with the budget stage blocked, the cycle
// still returns, tierSweepRunning is untouched, and a second cycle starts no
// second budget run.
func TestTierSweepCycleBudgetDoesNotHold(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 26, 15, 0, 0, 0, time.UTC)
	d, _, logged := budgetCycleDaemon(t, now)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	releaseBudget := func() { once.Do(func() { close(release) }) }
	defer releaseBudget()
	var starts atomic.Int32
	d.tierSweepSeams.launch = func(_ context.Context, st tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
		budget := slices.Contains(st.tiers, tiersweep.TierBudget)
		if budget {
			if starts.Add(1) == 1 {
				close(started)
			}
			// This fake launch runs on the budget goroutine: t.Fatalf is not
			// allowed there, so the bound reports an error and returns.
			select {
			case <-release:
			case <-time.After(signalWait): //testpolicy:allow no-sleep — a hang guard only: the fake budget launch waits for the test to release it, and a release that never comes fails here rather than hanging the run
				t.Error("the fake budget launch was not released within the wait")
				return tierSweepLaunch{exitCode: -1, err: errors.New("the fake budget launch bound passed")}
			}
		}
		writeRunnerResult(t, spec, now, budget)
		return tierSweepLaunch{exitCode: 0}
	}
	const secondSHA = "fedcba9876543210fedcba9876543210fedcba98"
	calls := 0
	d.tierSweepSeams.mainSHA = func(context.Context, string) (string, error) {
		calls++
		if calls == 1 {
			return runnerTestSHA, nil
		}
		return secondSHA, nil
	}
	cycle := d.startDogCycle("tier_sweep")
	defer cycle.close()
	ran := make(chan bool, 1)
	go func() { ran <- d.runTierSweepRig(context.Background(), cycle, "gastown", now) }()
	reached(t, "the budget stage's start", started)
	if !within(t, signalWait, "the sweep cycle", ran) {
		t.Fatal("the cycle deferred; every stage ran")
	}
	if d.tierSweepRunning.Load() {
		t.Error("the budget stage set tierSweepRunning, which holds the next cycle, early run and smoke")
	}
	// A second cycle, at another tip, starts while the budget stage is blocked.
	cycle2 := d.startDogCycle("tier_sweep")
	defer cycle2.close()
	ran2 := make(chan bool, 1)
	go func() {
		ran2 <- d.runTierSweepRig(context.Background(), cycle2, "gastown", now)
	}()
	if !within(t, signalWait, "the second cycle", ran2) {
		t.Fatal("the second cycle deferred; every stage ran")
	}
	if got := starts.Load(); got != 1 {
		t.Errorf("budget stage launches while the first is blocked = %d, want 1", got)
	}
	if got := strings.Count(logged.String(), "the previous budget check is still running"); got != 1 {
		t.Errorf("skipped budget starts logged %d time(s), want one line: %q", got, logged.String())
	}
	if d.tierSweepRunning.Load() {
		t.Error("the second cycle's budget stage set tierSweepRunning")
	}
	releaseBudget()
	within(t, signalWait, "the budget check", d.tierSweepBudgetCyclesDone())
}
