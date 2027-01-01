package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// writeBudgetLog writes the budget check's own log into the run's logs
// directory, as the runner does.
func writeBudgetLog(t *testing.T, spec sweeprunner.Spec, body string) {
	t.Helper()
	dir := filepath.Join(spec.OutDir, sweeprunner.LogsDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Errorf("creating the fake run's log directory: %v", err)
		return
	}
	if err := os.WriteFile(filepath.Join(dir, tiersweep.BudgetLogName), []byte(body), 0o644); err != nil {
		t.Errorf("writing the fake budget log: %v", err)
	}
}

// writeBudgetResult writes the result a fake runner launch produces for the
// budget stage: its only tier, GREEN or RED, with no BUDGET: or TIER: line.
func writeBudgetResult(t *testing.T, spec sweeprunner.Spec, now time.Time, red bool) {
	t.Helper()
	verdict := "GREEN passed=1 failed=0 skipped=0"
	if red {
		verdict = "RED passed=0 failed=1 skipped=0"
	}
	r := sweeprunner.Result{Rig: spec.Rig, SHA: spec.SHA, Started: now, Finished: now,
		Runner: sweeprunner.Runner{Backend: "docker", Image: spec.Image, CPUs: spec.CPUs},
		Tiers:  []sweeprunner.Tier{{Tier: tiersweep.TierBudget, Summary: "tier-sweep: budget " + verdict + " (logs /out/logs) in 1s"}}}
	if err := sweeprunner.Write(spec.OutDir, r); err != nil {
		t.Errorf("writing the fake result: %v", err)
	}
}

// TestTierSweepBudgetLog: the record is judged from the check's own log, and a
// log that was not read says so whatever the exit code.
func TestTierSweepBudgetLog(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	const (
		cpuLine  = "BUDGET: internal/a used 11s user CPU (sys 1s, wall 12s) (limit 10s user CPU); slowest:\n"
		wallLine = "TIER: internal/b took 45s of wall time, over the unit tier's 5s per package\n"
	)
	wantOver := []tiersweep.BudgetOver{
		{Package: "internal/b", Kind: "wall", Seconds: 45},
		{Package: "internal/a", Kind: "cpu", Firm: true, Confirmed: true, Seconds: 11},
	}
	for _, c := range []struct {
		name                  string
		red, missing, symlink bool
		log                   string
		wantOver              []tiersweep.BudgetOver
		wantUnread            string
	}{
		{"a RED result with no overrun line is judged from the log", true, false, false, cpuLine + wallLine, wantOver, ""},
		{"a missing log on a GREEN result is not read", false, true, false, "", nil, "budget log not read: sweeprunner: read run log "},
		{"a missing log on a RED result is not read", true, true, false, "", nil, "budget log not read: sweeprunner: read run log "},
		{"a symlinked log on a GREEN result is not read", false, false, true, "", nil, "budget log not read: sweeprunner: read run log "},
		{"a symlinked log on a RED result is not read", true, false, true, "", nil, "budget log not read: sweeprunner: read run log "},
		{"an empty log on a GREEN result is not read", false, false, false, "", nil, "budget log not read: empty"},
		{"an empty log on a RED result is not read", true, false, false, "", nil, "budget log not read: empty"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, bd := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
			d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
			var logs strings.Builder
			d.logger = log.New(&logs, "", 0)
			d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, s sweeprunner.Spec) tierSweepLaunch {
				writeBudgetResult(t, s, now, c.red)
				switch {
				case c.symlink:
					target := filepath.Join(t.TempDir(), "target.log")
					if err := os.WriteFile(target, []byte(cpuLine), 0o644); err != nil {
						t.Errorf("writing the symlink target: %v", err)
					}
					dir := filepath.Join(s.OutDir, sweeprunner.LogsDirName)
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Errorf("creating the fake run's log directory: %v", err)
					} else if err := os.Symlink(target, filepath.Join(dir, tiersweep.BudgetLogName)); err != nil {
						t.Errorf("linking the fake budget log: %v", err)
					}
				case !c.missing:
					writeBudgetLog(t, s, c.log)
				}
				return tierSweepLaunch{exitCode: -1}
			}
			d.TierSweepBudgetStep(context.Background(), "gastown", runnerTestSHA)
			path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
			rec, err := tiersweep.ReadBudgetRecord(path)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(rec.Over, c.wantOver) {
				t.Errorf("Over = %+v, want %+v", rec.Over, c.wantOver)
			}
			if c.wantUnread == "" {
				if rec.Unreadable != "" {
					t.Errorf("Unreadable = %q, want empty", rec.Unreadable)
				}
			} else if !strings.HasPrefix(rec.Unreadable, c.wantUnread) ||
				(strings.HasSuffix(c.wantUnread, "empty") && rec.Unreadable != c.wantUnread) {
				t.Errorf("Unreadable = %q, want %q", rec.Unreadable, c.wantUnread)
			}
			wantLines := 0
			if c.wantUnread != "" {
				wantLines = 1
			}
			if got := strings.Count("\n"+logs.String(), "\ntier_sweep: gastown: budget log not read:"); got != wantLines {
				t.Errorf("log = %q, want %d line(s) saying the budget log was not read", logs.String(), wantLines)
			}
		})
	}
}

// TestTierSweepBudgetStepVerdictLog: a written budget record logs its finished
// line and each overrun, an unreadable record carries its reason, and a record
// that cannot be written logs no finished line.
func TestTierSweepBudgetStepVerdictLog(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	const (
		firm = "BUDGET: internal/a used 11s user CPU (sys 1s, wall 12s) (limit 10s user CPU); slowest:\n"
		soft = "BUDGET (reported only, 12.5s > 10s): internal/b used 12.5s user CPU (limit 10s user CPU)\n"
	)
	finished := "tier_sweep: gastown: budget check " + runnerTestSHA[:8] + " finished (exit 0): "
	for _, c := range []struct {
		name                   string
		body                   string
		missingLog, blockWrite bool
		want, notWant          []string
		wantOverLines          int
	}{
		{"a check with no overrun logs its finished line", "PASS\n", false, false,
			[]string{finished + "0 over, 0 confirmed"}, []string{"budget over:", "unreadable:"}, 0},
		{"a firm and a reported-only overrun log one line each", firm + soft, false, false,
			[]string{finished + "2 over, 1 confirmed",
				"tier_sweep: gastown: budget over: internal/a cpu 11s, firm, confirmed",
				"tier_sweep: gastown: budget over: internal/b cpu 12.5s, reported only, not confirmed"},
			[]string{"unreadable:"}, 2},
		{"a check whose log cannot be read carries the unreadable reason", "", true, false,
			[]string{finished + "no verdict; unreadable: budget log not read:"}, []string{"budget over:", "0 over"}, 0},
		{"a record that cannot be written logs no finished line", firm, false, true,
			[]string{"writing the budget record"}, []string{"finished (exit", "budget over:"}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, bd := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
			d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
			var logs strings.Builder
			d.logger = log.New(&logs, "", 0)
			path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
			if c.blockWrite {
				if err := os.MkdirAll(path, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, s sweeprunner.Spec) tierSweepLaunch {
				writeBudgetResult(t, s, now, false)
				if !c.missingLog {
					writeBudgetLog(t, s, c.body)
				}
				return tierSweepLaunch{exitCode: -1}
			}
			d.TierSweepBudgetStep(context.Background(), "gastown", runnerTestSHA)
			for _, want := range c.want {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("log = %q, want %q", logs.String(), want)
				}
			}
			for _, notWant := range c.notWant {
				if strings.Contains(logs.String(), notWant) {
					t.Errorf("log = %q, must not contain %q", logs.String(), notWant)
				}
			}
			if got := strings.Count(logs.String(), "budget over:"); got != c.wantOverLines {
				t.Errorf("log = %q, budget over lines = %d, want %d", logs.String(), got, c.wantOverLines)
			}
		})
	}
}

// TestTierSweepBudgetKeepsRuns: a budget step whose log was not read keeps the
// earlier runs in the record it writes.
func TestTierSweepBudgetKeepsRuns(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	kept := []map[string]float64{{"internal/a": 2.5}}
	for _, c := range []struct {
		name, body string
		missing    bool
	}{
		{"a missing log keeps the earlier runs", "", true},
		{"an empty log keeps the earlier runs", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, bd := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
			d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
			path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
			prev := tiersweep.BudgetRecord{At: now.Add(-25 * time.Hour), SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Runs: kept}
			if err := tiersweep.WriteBudgetRecord(path, prev); err != nil {
				t.Fatal(err)
			}
			d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, s sweeprunner.Spec) tierSweepLaunch {
				writeBudgetResult(t, s, now, false)
				if !c.missing {
					writeBudgetLog(t, s, c.body)
				}
				return tierSweepLaunch{exitCode: -1}
			}
			d.TierSweepBudgetStep(context.Background(), "gastown", runnerTestSHA)
			rec, err := tiersweep.ReadBudgetRecord(path)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(rec.Runs, kept) || rec.Unreadable == "" {
				t.Errorf("record = %+v (%v), want the unread record with runs %v", rec, err, kept)
			}
		})
	}
}

// TestTierSweepBudgetLoadLog: a judged load factor logs its package count and
// an excused overrun's line says it was excused by load.
func TestTierSweepBudgetLoadLog(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, bd := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
	var logs strings.Builder
	d.logger = log.New(&logs, "", 0)
	path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
	prevRuns := map[string]float64{"internal/a": 5}
	var body strings.Builder
	for i := 0; i < 10; i++ {
		pkg := fmt.Sprintf("internal/p%d", i)
		prevRuns[pkg] = 1
		fmt.Fprintf(&body, "CPU: %s 1.5s\n", pkg)
	}
	body.WriteString("CPU: internal/a 14s\nBUDGET: internal/a used 14s user CPU (sys 1s, wall 99s) (limit 10s user CPU); slowest:\n")
	prev := tiersweep.BudgetRecord{At: now.Add(-25 * time.Hour), SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Runs: []map[string]float64{prevRuns}}
	if err := tiersweep.WriteBudgetRecord(path, prev); err != nil {
		t.Fatal(err)
	}
	d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, s sweeprunner.Spec) tierSweepLaunch {
		writeBudgetResult(t, s, now, false)
		writeBudgetLog(t, s, body.String())
		return tierSweepLaunch{exitCode: -1}
	}
	d.TierSweepBudgetStep(context.Background(), "gastown", runnerTestSHA)
	for _, want := range []string{
		"tier_sweep: gastown: budget load factor 1.50 from 11 packages",
		"tier_sweep: gastown: budget over: internal/a cpu 14s, firm, excused by load",
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log = %q, want %q", logs.String(), want)
		}
	}
}

// TestTierSweepBudgetExcerpt: a RED budget check with no overrun line names its
// failing lines to the daemon log and in Unreadable, with a URL's credentials
// scrubbed from both.
func TestTierSweepBudgetExcerpt(t *testing.T) {
	t.Parallel()
	token := "ghp_" + strings.Repeat("a", 36)
	credURL := "https://bot:" + token + "@forgejo:3000/o/r.git"
	cleanURL := "https://forgejo:3000/o/r.git"
	for _, c := range []struct {
		name, log, wantSuffix string
		wantLogged            []string
	}{
		{"a RED run whose only failure is one test names its lines",
			"=== RUN   TestOnlyFailure\n    only_test.go:12: got 1, want 2\n--- FAIL: TestOnlyFailure (0.00s)\nFAIL\n",
			"; --- FAIL: TestOnlyFailure (0.00s)",
			[]string{"=== RUN TestOnlyFailure", "only_test.go:12: got 1, want 2", "--- FAIL: TestOnlyFailure (0.00s)"}},
		{"a URL with credentials in a failing line is stripped before logging and storing",
			"--- FAIL: TestSecret (0.00s) fetch " + credURL + "\n",
			"; --- FAIL: TestSecret (0.00s) fetch " + cleanURL,
			[]string{"--- FAIL: TestSecret (0.00s) fetch " + cleanURL}},
		{"a URL with credentials in an unread line is stripped before logging and storing",
			"BUDGET: " + credURL + " failed\n",
			"; BUDGET: " + cleanURL + " failed",
			[]string{"BUDGET: " + cleanURL + " failed"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			logs, unreadable := runBudgetExcerpt(t, c.log)
			for _, line := range c.wantLogged {
				if !strings.Contains(logs, line) {
					t.Errorf("daemon log lacks %q", line)
				}
			}
			if !strings.HasSuffix(unreadable, c.wantSuffix) {
				t.Errorf("Unreadable lacks suffix %q", c.wantSuffix)
			}
			if strings.Contains(logs, token) || strings.Contains(logs, "bot:") ||
				strings.Contains(unreadable, token) || strings.Contains(unreadable, "bot:") {
				t.Error("a URL's credentials reached the daemon log or Unreadable")
			}
		})
	}
}

// runBudgetExcerpt runs the budget step on a RED run whose log is body and
// returns the daemon log and the record's Unreadable.
func runBudgetExcerpt(t *testing.T, body string) (string, string) {
	t.Helper()
	now := atHour(time.Now(), 15)
	d, bd := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
	var logs strings.Builder
	d.logger = log.New(&logs, "", 0)
	d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, s sweeprunner.Spec) tierSweepLaunch {
		writeBudgetResult(t, s, now, true)
		writeBudgetLog(t, s, body)
		return tierSweepLaunch{exitCode: -1}
	}
	d.TierSweepBudgetStep(context.Background(), "gastown", runnerTestSHA)
	path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
	rec, err := tiersweep.ReadBudgetRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	return logs.String(), rec.Unreadable
}

// TestTierSweepBudgetExcerptBound: a failed budget check logs at most 40
// excerpt lines, and at most 8 KiB with one cut notice.
func TestTierSweepBudgetExcerptBound(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, body string
		wantCut    bool
	}{
		{"200 marker lines log at most 40 excerpt lines", strings.Repeat("FAIL pkg\n", 200), false},
		{"40 very long lines stop within 8 KiB with one cut notice", strings.Repeat("FAIL "+strings.Repeat("x", 1000)+"\n", 40), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			logs, _ := runBudgetExcerpt(t, c.body)
			var lines, total, cuts int
			var afterCut bool
			for _, line := range strings.Split(logs, "\n") {
				excerpt := strings.HasPrefix(line, "tier_sweep: gastown: budget check failure excerpt: ")
				notice := strings.Contains(line, "budget check failure excerpt was cut")
				if !excerpt && !notice {
					continue
				}
				total += len(line) + 1
				if excerpt {
					lines++
					if afterCut {
						t.Error("an excerpt line was logged after the cut notice")
					}
				} else {
					cuts++
					afterCut = true
				}
			}
			if lines == 0 || lines > 40 {
				t.Errorf("logged %d excerpt lines, want 1..40", lines)
			}
			if total > 8*1024 {
				t.Errorf("logged %d bytes of excerpt messages, want at most %d", total, 8*1024)
			}
			if (cuts == 1) != c.wantCut {
				t.Errorf("cut notices = %d, wantCut = %t", cuts, c.wantCut)
			}
		})
	}
}

// TestTierSweepBudgetExcerptFirst: Unreadable names the first failing-test or
// panic line, else the first FAIL line, else the last non-exit-status line.
func TestTierSweepBudgetExcerptFirst(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, log, want string
	}{
		{"two lines of context before a --- FAIL line name it", "context one\ncontext two\n--- FAIL: TestContext (0.00s)\n", "; --- FAIL: TestContext (0.00s)"},
		{"an indented --- FAIL line is named", "context\n    --- FAIL: TestSub (0.00s)\n", "; --- FAIL: TestSub (0.00s)"},
		{"a panic line is named", "context\npanic: boom\n", "; panic: boom"},
		{"FAIL is named with no failing test or panic", "ok\tpkg\nFAIL\tpkg\n", "; FAIL pkg"},
		{"no marker names the last line that is not an exit status", "first reason\nthe last reason\nexit status 1\n", "; the last reason"},
		{"only an exit status names nothing", "exit status 1\n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, unreadable := runBudgetExcerpt(t, c.log)
			if c.want == "" {
				if !strings.Contains(unreadable, "budget exited") || strings.Contains(unreadable, "; ") {
					t.Errorf("Unreadable = %q, want only the exit line, no appended excerpt line", unreadable)
				}
			} else if !strings.HasSuffix(unreadable, c.want) {
				t.Errorf("Unreadable = %q, want suffix %q", unreadable, c.want)
			}
		})
	}
}

func TestTierSweepBudgetRetry(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	const oldSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, c := range []struct {
		name, sha string
		want      int
	}{
		{"unreadable 7h old at a new commit retries", runnerTestSHA, 1},
		{"unreadable 7h old at the same commit does not retry", oldSHA, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, _ := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
			path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, "gastown")), "gastown-budget.json")
			oldAt := now.Add(-7 * time.Hour)
			if err := tiersweep.WriteBudgetRecord(path, tiersweep.BudgetRecord{At: oldAt, SHA: oldSHA, Unreadable: "budget log not read: empty"}); err != nil {
				t.Fatal(err)
			}
			var launches int
			d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, s sweeprunner.Spec) tierSweepLaunch {
				launches++
				writeBudgetResult(t, s, now, false)
				return tierSweepLaunch{exitCode: -1}
			}
			d.TierSweepBudgetStep(context.Background(), "gastown", c.sha)
			if launches != c.want {
				t.Errorf("launches = %d, want %d", launches, c.want)
			}
			if c.want == 1 {
				if rec, err := tiersweep.ReadBudgetRecord(path); err != nil || !rec.At.Equal(now) || rec.SHA != c.sha {
					t.Errorf("record = %+v, %v; want a record at %s for %s", rec, err, now, c.sha)
				}
			}
		})
	}
}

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
					writeRunnerResult(t, s, now, true)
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
			d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, s sweeprunner.Spec) tierSweepLaunch {
				writeBudgetLog(t, s, over)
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
			if len(bd.created) != 1 || bd.created[0].Title != "tier budget: internal/a over its time budget" || !slices.Equal(bd.created[0].Labels, []string{tierBudgetLabel, tierBudgetOverseerLabel}) {
				t.Fatalf("created = %+v, want one %s %s bead for internal/a", bd.created, tierBudgetLabel, tierBudgetOverseerLabel)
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
