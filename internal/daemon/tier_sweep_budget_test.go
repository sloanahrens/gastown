package daemon

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

func TestTierSweepBudgetStep(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	for _, c := range []struct {
		name, rig, wantLog, notLog                                string
		pre                                                       *tiersweep.BudgetRecord
		noRunner, bad, write, cancel, wantRec, decline, badRunner bool
		launches                                                  int
	}{
		{"due runs the budget stage and writes the judged record", "gastown", "", "", nil, false, false, true, false, true, false, false, 1},
		{"not due runs nothing", "gastown", "", "", &tiersweep.BudgetRecord{At: now.Add(-time.Hour)}, false, false, true, false, false, false, false, 0},
		{"another rig runs nothing", "devops", "", "", nil, false, false, true, false, false, false, false, 0},
		{"no runner runs nothing", "gastown", "no sweep runner configured", "", nil, true, false, true, false, false, false, false, 0},
		{"a runner that cannot render logs its error", "gastown", "spec.cpus", "no sweep runner configured", nil, false, false, false, false, false, false, true, 0},
		{"a corrupt record is replaced by the judged record", "gastown", "budget record unreadable", "", nil, false, true, true, false, true, false, false, 1},
		{"a corrupt record with a stage that does not run keeps the Unreadable record", "gastown", "budget record unreadable", "", nil, false, true, false, false, false, true, false, 1},
		{"a preflight-declined stage with a live context writes no record", "gastown", "budget stage did not run", "", nil, false, false, false, false, false, true, false, 1},
		{"a stage that never ran before the context ended writes no record", "gastown", "budget stage did not run", "", nil, false, false, false, true, false, false, false, 1},
		{"a context that ended writes no record", "gastown", "budget stage did not run", "", nil, false, false, true, true, false, false, false, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, bd := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
			if c.noRunner {
				d.patrolConfig.Patrols.TierSweep.Runner = nil
			} else if c.badRunner {
				d.patrolConfig.Patrols.TierSweep.Runner.CPUs = 0
			}
			var logs strings.Builder
			d.logger = log.New(&logs, "", 0)
			path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
			if c.pre != nil {
				if err := tiersweep.WriteBudgetRecord(path, *c.pre); err != nil {
					t.Fatal(err)
				}
			}
			if c.bad {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("not json"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var launches int
			var got tierSweepStage
			d.tierSweepSeams.launch = func(_ context.Context, st tierSweepStage, s sweeprunner.Spec) tierSweepLaunch {
				launches++
				got = st
				if c.cancel {
					cancel()
				}
				if c.write {
					r := sweeprunner.Result{Rig: s.Rig, SHA: s.SHA, Started: now, Finished: now,
						Runner: sweeprunner.Runner{Backend: "docker", Image: s.Image, CPUs: s.CPUs},
						Tiers:  []sweeprunner.Tier{{Tier: "budget", Summary: "tier-sweep: budget RED passed=0 failed=1 skipped=0 (logs /out/logs) in 1s"}}}
					if err := sweeprunner.Write(s.OutDir, r); err != nil {
						t.Errorf("writing the fake result: %v", err)
					}
				}
				return tierSweepLaunch{exitCode: -1, declined: c.decline}
			}
			d.TierSweepBudgetStep(ctx, c.rig, runnerTestSHA)
			if launches != c.launches {
				t.Errorf("launches = %d, want %d", launches, c.launches)
			}
			if !strings.Contains(logs.String(), c.wantLog) || (c.notLog != "" && strings.Contains(logs.String(), c.notLog)) {
				t.Errorf("log = %q, want %q, not %q", logs.String(), c.wantLog, c.notLog)
			}
			rec, err := tiersweep.ReadBudgetRecord(path)
			if c.wantRec {
				// The launch count above pins slot: true: without it the step finds no off-host runner and launches nothing.
				if !slices.Equal(got.tiers, []string{"budget"}) || got.budget != 30*time.Minute || got.rig != "gastown" || got.tested != runnerTestSHA || !rec.At.Equal(now) || rec.SHA != runnerTestSHA {
					t.Errorf("stage = %+v, record = %+v (%v)", got, rec, err)
				}
				if _, err := os.Stat(tierSweepStatePath(d.config.TownRoot, "gastown")); !os.IsNotExist(err) || len(bd.created) != 0 {
					t.Errorf("state err = %v, beads = %d; want no state and no bead", err, len(bd.created))
				}
			} else if c.bad {
				if !rec.At.IsZero() || len(rec.Over) != 0 || rec.Unreadable == "" {
					t.Errorf("record = %+v (%v), want the Unreadable record", rec, err)
				}
			} else if c.pre != nil {
				if err != nil || !rec.At.Equal(c.pre.At) {
					t.Errorf("record = %+v, %v; want the old record", rec, err)
				}
			} else if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("budget record exists (err = %v), want none", err)
			}
		})
	}
}

// TestTierSweepBudgetStepFilesBeads: a judged record with a confirmed overrun
// files its bead through the sweep's bead store, while a stage that did not run
// and a record that could not be written file nothing.
func TestTierSweepBudgetStepFilesBeads(t *testing.T) {
	t.Parallel()
	const over = "BUDGET: internal/a used 11s user CPU (sys 1s, wall 12s) (limit 10s user CPU); slowest:\n"
	for _, c := range []struct {
		name                         string
		decline, blockPath, wantFile bool
	}{
		{"a step with a confirmed overrun files its bead", false, false, true},
		{"a stage that did not run files none", true, false, false},
		{"a record that cannot be written files none", false, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			now := atHour(time.Now(), 15)
			d, bd := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
			tierSweepWriteTemplate(t, d)
			var opened []string
			d.tierSweepSeams.beads = func(rig string) tierSweepBeadStore { opened = append(opened, rig); return bd }
			path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
			if c.blockPath {
				if err := os.MkdirAll(path, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, _ sweeprunner.Spec) tierSweepLaunch {
				return tierSweepLaunch{output: over, exitCode: 1, err: errors.New("the runner failed"), declined: c.decline}
			}
			d.TierSweepBudgetStep(context.Background(), "gastown", runnerTestSHA)
			if !c.wantFile {
				if len(bd.created) != 0 || len(opened) != 0 {
					t.Errorf("created = %+v, opened = %q; want no bead and no store opened", bd.created, opened)
				}
				return
			}
			if !slices.Equal(opened, []string{"gastown"}) {
				t.Errorf("opened bead store for %q, want [gastown]", opened)
			}
			if len(bd.created) != 1 || bd.created[0].Title != "tier budget: internal/a over its time budget" || !slices.Equal(bd.created[0].Labels, []string{tierBudgetLabel}) {
				t.Fatalf("created = %+v, want one %s bead for internal/a", bd.created, tierBudgetLabel)
			}
			rec, err := tiersweep.ReadBudgetRecord(path)
			if err != nil || len(rec.Over) != 1 || !rec.Over[0].Confirmed {
				t.Errorf("record = %+v (%v), want the confirmed internal/a overrun", rec, err)
			}
		})
	}
}

func TestTierSweepBudgetStartContext(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name           string
		nilCtx, panics bool
	}{
		{"the step gets the daemon context, which ends on cancel", false, false},
		{"a nil daemon context still gives a live context", true, false},
		{"a panicking step frees the guard and closes done", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{logger: log.New(&lockedBuffer{}, "", 0)}
			if !c.nilCtx {
				d.ctx, d.cancel = context.WithCancel(context.Background())
				defer d.cancel()
			}
			got := make(chan context.Context, 1)
			d.tierSweepSeams.budget = func(ctx context.Context, _, _ string) {
				got <- ctx
				if c.panics {
					panic("budget probe boom")
				}
			}
			d.StartTierSweepBudget("gastown", "aaa")
			ctx := within(t, signalWait, "the budget step", got)
			within(t, signalWait, "the budget check goroutine", d.tierSweepBudgetCyclesDone())
			if c.nilCtx {
				if err := ctx.Err(); err != nil {
					t.Errorf("context err = %v, want a live context", err)
				}
				return
			}
			d.cancel()
			within(t, signalWait, "the step context ending on cancel", ctx.Done())
			if c.panics {
				if d.tierSweepBudgetRunning.Load() {
					t.Error("the guard is still held after the panicking step")
				}
				recs := d.heartbeatPanics.since(time.Time{})
				if len(recs) != 1 || recs[0].step != "patrol:tier_sweep_budget" || recs[0].value != "budget probe boom" {
					t.Errorf("records = %+v, want one patrol:tier_sweep_budget record holding the panic", recs)
				}
			}
		})
	}
}

func TestTierSweepBudgetStartOnce(t *testing.T) {
	t.Parallel()
	logged := &lockedBuffer{}
	d := &Daemon{logger: log.New(logged, "", 0)}
	entered := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var got []string
	calls := 0
	d.tierSweepSeams.budget = func(_ context.Context, rig, sha string) {
		mu.Lock()
		calls++
		n := calls
		got = append(got, rig+"@"+sha)
		mu.Unlock()
		if n == 1 {
			close(entered)
			select {
			case <-release:
			case <-time.After(signalWait): //testpolicy:allow no-sleep — a hang guard only: the check waits for the test to release it, and a release that never comes fails here rather than hanging the run
				t.Error("the started budget check was not released within the wait")
			}
		}
	}
	d.StartTierSweepBudget("gastown", "aaa")
	within(t, signalWait, "the started budget check", entered)
	d.StartTierSweepBudget("rig-two", "bbb")
	if !strings.Contains(logged.String(), "still running") {
		t.Errorf("log = %q, want the line that says the running check skipped this one", logged.String())
	}
	close(release)
	within(t, signalWait, "the budget check goroutine", d.tierSweepBudgetCyclesDone())
	d.StartTierSweepBudget("gastown", "ccc")
	within(t, signalWait, "the later budget check goroutine", d.tierSweepBudgetCyclesDone())
	mu.Lock()
	defer mu.Unlock()
	want := []string{"gastown@aaa", "gastown@ccc"}
	if !slices.Equal(got, want) {
		t.Errorf("budget checks ran with %v, want %v", got, want)
	}
}
