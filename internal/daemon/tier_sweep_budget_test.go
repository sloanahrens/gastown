package daemon

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

func TestTierSweepBudgetStep(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	for _, c := range []struct {
		name, rig, wantLog                    string
		pre                                   *tiersweep.BudgetRecord
		noRunner, bad, write, cancel, wantRec bool
		launches                              int
	}{
		{"due runs the budget stage and writes the judged record", "gastown", "", nil, false, false, true, false, true, 1},
		{"not due runs nothing", "gastown", "", &tiersweep.BudgetRecord{At: now.Add(-time.Hour)}, false, false, true, false, false, 0},
		{"another rig runs nothing", "devops", "", nil, false, false, true, false, false, 0},
		{"no runner runs nothing", "gastown", "no sweep runner configured", nil, true, false, true, false, false, 0},
		{"unreadable record runs nothing", "gastown", "budget record unreadable", nil, false, true, true, false, false, 0},
		{"a stage that never ran writes no record", "gastown", "budget stage did not run", nil, false, false, false, true, false, 1},
		{"a context that ended writes no record", "gastown", "budget stage did not run", nil, false, false, true, true, false, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, bd := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
			if c.noRunner {
				d.patrolConfig.Patrols.TierSweep.Runner = nil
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
				return tierSweepLaunch{exitCode: 0}
			}
			d.TierSweepBudgetStep(ctx, c.rig, runnerTestSHA)
			if launches != c.launches {
				t.Errorf("launches = %d, want %d", launches, c.launches)
			}
			if !strings.Contains(logs.String(), c.wantLog) {
				t.Errorf("log = %q, want %q", logs.String(), c.wantLog)
			}
			rec, err := tiersweep.ReadBudgetRecord(path)
			if c.wantRec {
				if !slices.Equal(got.tiers, []string{"budget"}) || !got.slot || got.budget != 30*time.Minute || got.rig != "gastown" || got.tested != runnerTestSHA || !rec.At.Equal(now) || rec.SHA != runnerTestSHA || rec.Unreadable != "budget exited 1 with no overrun line" {
					t.Errorf("stage = %+v, record = %+v (%v)", got, rec, err)
				}
				if _, err := os.Stat(tierSweepStatePath(d.config.TownRoot, "gastown")); !os.IsNotExist(err) || len(bd.created) != 0 {
					t.Errorf("state err = %v, beads = %d; want no state and no bead", err, len(bd.created))
				}
			} else if c.bad {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("corrupt record removed: %v", err)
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
