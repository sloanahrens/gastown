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
	want := tiersweep.BudgetRecord{At: now, SHA: runnerTestSHA, Unreadable: "budget exited 1 with no overrun line"}
	if !reflect.DeepEqual(red.budget, want) {
		t.Errorf("budget record after a RED stage = %+v, want %+v", red.budget, want)
	}
	if !reflect.DeepEqual(red.state, notDue.state) || red.state.LastGreenSHA != runnerTestSHA {
		t.Errorf("sweep record after a RED stage = %+v (green sha %q), want the not-due cycle's %+v at %s", red.state, red.state.LastGreenSHA, notDue.state, runnerTestSHA)
	}
	if !reflect.DeepEqual(red.beads, notDue.beads) {
		t.Errorf("bead store after a RED budget stage = %+v, want the not-due cycle's %+v", red.beads, notDue.beads)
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
			blockUntil(t, "the budget stage's release", release)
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
	if got := strings.Count(logged.String(), "daily budget check is still running"); got != 1 {
		t.Errorf("skipped budget starts logged %d time(s), want one line: %q", got, logged.String())
	}
	if d.tierSweepRunning.Load() {
		t.Error("the second cycle's budget stage set tierSweepRunning")
	}
	releaseBudget()
	within(t, signalWait, "the budget check", d.tierSweepBudgetCyclesDone())
}

// TestTierSweepCycleBudgetStops: the budget stage runs on the daemon's
// context, not the cycle's: the cycle's cancel leaves it live, and d.cancel
// ends it before it writes a record.
func TestTierSweepCycleBudgetStops(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 26, 15, 0, 0, 0, time.UTC)
	d, _, _ := budgetCycleDaemon(t, now)
	d.tierSweepSeams.budgetTimer = runnerBudgetSpent
	daemonCtx, cancelDaemon := context.WithCancel(context.Background())
	d.ctx, d.cancel = daemonCtx, cancelDaemon
	defer cancelDaemon()
	stageCtx := make(chan context.Context, 1)
	d.tierSweepSeams.launch = func(ctx context.Context, st tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
		if slices.Contains(st.tiers, tiersweep.TierBudget) {
			stageCtx <- ctx
			blockUntil(t, "the budget stage's context to end", ctx.Done())
			return tierSweepLaunch{exitCode: -1, err: ctx.Err()}
		}
		writeRunnerResult(t, spec, now, false)
		return tierSweepLaunch{exitCode: 0}
	}
	cycleCtx, cancelCycle := context.WithCancel(context.Background())
	defer cancelCycle()
	cycle := d.startDogCycle("tier_sweep")
	defer cycle.close()
	if !d.runTierSweepRig(cycleCtx, cycle, "gastown", now) {
		t.Fatal("the cycle deferred; every stage ran")
	}
	cancelCycle()
	ctx := within(t, signalWait, "the budget stage's start", stageCtx)
	if err := ctx.Err(); err != nil {
		t.Fatalf("the budget stage's context ended with the cycle's (%v), want live until d.cancel", err)
	}
	d.cancel()
	reached(t, "the budget stage's context to end", ctx.Done())
	within(t, signalWait, "the budget check", d.tierSweepBudgetCyclesDone())
	path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("budget record written for an ended context (err = %v), want none", err)
	}
}

// TestTierSweepCycleBudgetEarlyReturn: a cycle that returns before writing its
// record launches no budget stage, even while the check is due.
func TestTierSweepCycleBudgetEarlyReturn(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 26, 15, 0, 0, 0, time.UTC)
	d, _, _ := budgetCycleDaemon(t, now)
	d.tierSweepSeams.budgetTimer = runnerBudgetSpent
	var runs atomic.Int32
	d.tierSweepSeams.launch = func(_ context.Context, st tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
		if slices.Contains(st.tiers, tiersweep.TierBudget) {
			runs.Add(1)
		}
		return tierSweepLaunch{exitCode: 0}
	}
	d.tierSweepSeams.worktree = func(context.Context, string, string, string) (func(), error) {
		return nil, errors.New("no tree")
	}
	path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("budget record exists before the cycle (err = %v), want the check due with none", err)
	}
	cycle := d.startDogCycle("tier_sweep")
	defer cycle.close()
	if d.runTierSweepRig(context.Background(), cycle, "gastown", now) {
		t.Fatal("a cycle whose checkout failed reached a verdict")
	}
	within(t, signalWait, "the budget check", d.tierSweepBudgetCyclesDone())
	if got := runs.Load(); got != 0 {
		t.Errorf("budget stage launched %d time(s) by a cycle that returned before writing its record, want 0", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("budget record exists after an early return (err = %v), want none", err)
	}
}
