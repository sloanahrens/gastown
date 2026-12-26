package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// runnerTestSHA is a tip the runner stages can put in a Spec: 40 lower-case hex
// digits, the one shape sweeprunner.Spec accepts.
const runnerTestSHA = "0123456789abcdef0123456789abcdef01234567"

// runnerTestConfig is a runner block every field of which a backend can render.
func runnerTestConfig(t *testing.T) *config.TierSweepRunnerConfig {
	t.Helper()
	return &config.TierSweepRunnerConfig{
		Backend:    config.TierSweepRunnerDocker,
		Image:      "gt-polecat:test",
		CPUs:       8,
		Memory:     24,
		Jobs:       4,
		OutputRoot: filepath.Join(t.TempDir(), "out"),
		Context:    "colima-gt-sbx",
		Dind:       true,
	}
}

// runnerTestResult is the result.json a fake launch writes: the integration
// tier GREEN and the race tier RED, so one run shows both verdicts reaching the
// record.
func runnerTestResult(spec sweeprunner.Spec, now time.Time) sweeprunner.Result {
	return sweeprunner.Result{
		Rig:      spec.Rig,
		SHA:      spec.SHA,
		Started:  now.Add(-10 * time.Minute),
		Finished: now,
		Runner:   sweeprunner.Runner{Backend: config.TierSweepRunnerDocker, Image: spec.Image, CPUs: spec.CPUs},
		Tiers: []sweeprunner.Tier{
			{Tier: "integration", Summary: "tier-sweep: integration GREEN passed=66 failed=0 skipped=2 (logs /out/logs) in 5m2s", Command: "go test -count=1 ./..."},
			{Tier: "race", Summary: "tier-sweep: race RED passed=3 failed=1 skipped=0 failed: ./internal/cmd (logs /out/logs) in 2m1s"},
		},
	}
}

// runnerBudgetSpent is a stage budget that has already passed: a wait for a
// result that is not on the host at its first look ends RED, with no real time
// spent. It stands in for a budget so a test never waits out a clock.
func runnerBudgetSpent(time.Duration) (<-chan time.Time, func()) {
	spent := make(chan time.Time, 1)
	spent <- time.Time{}
	return spent, func() {}
}

// runnerBudgetNeverEnds is a stage budget that does not pass within a test: the
// wait it bounds ends by the cycle's own cancel or by a result, never by the
// budget, so a test does not depend on how loaded the host is.
func runnerBudgetNeverEnds(time.Duration) (<-chan time.Time, func()) {
	return make(chan time.Time), func() {}
}

// runnerCycleDaemon is a sweep daemon whose runner block is set and whose shell
// stage is answered by the test, while the container stage keeps the production
// path: the runner branch is what the tests below exercise.
func runnerCycleDaemon(t *testing.T, now time.Time, cfg *config.TierSweepRunnerConfig, shell string) (*Daemon, *tierSweepFakeBeads) {
	t.Helper()
	d, _, bd, _ := newTierSweepDaemon(t, now, "gastown")
	d.patrolConfig.Patrols.TierSweep.Runner = cfg
	// The daily budget check has its own test; here it is stubbed so a cycle
	// launches only the stages the runner test asks for.
	d.tierSweepSeams.budget = func(context.Context, string, string) {}
	// A cycle starts the budget check on its own goroutine; join it here under
	// a bound so no test leaves one writing into its removed temp town.
	t.Cleanup(func() { within(t, signalWait, "the budget check", d.tierSweepBudgetCyclesDone()) })
	// The run's teardown goes through the daemon's command seam; no test here
	// starts a process.
	d.execCmd = func(*exec.Cmd) ([]byte, []byte, error) { return nil, nil, nil }
	d.tierSweepSeams.mainSHA = func(context.Context, string) (string, error) { return runnerTestSHA, nil }
	d.tierSweepSeams.worktree = func(context.Context, string, string, string) (func(), error) { return func() {}, nil }
	d.tierSweepSeams.run = func(ctx context.Context, dir string, st tierSweepStage) tierSweepStageResult {
		if st.slot {
			return d.tierSweepRunStage(ctx, dir, st)
		}
		return tierSweepStageResult{output: shell, exitCode: 0, ran: true}
	}
	return d, bd
}

// With a runner configured, the container stage leaves the host: the daemon
// renders a Spec, launches it, reads the result.json the run wrote, and records
// the same verdicts, counts and logs a host stage's summary lines give it. The
// run starts its own engine, so the stage takes no container-gate slot
// (gt-z4ppb).
func TestTierSweepRunnerStageLaunchesAndReadsTheResult(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	const shellSummary = "tier-sweep: shell GREEN passed=3 failed=0 skipped=0 (logs /tmp/tier-sweep.x)\n"
	cfg := runnerTestConfig(t)
	d, bd := runnerCycleDaemon(t, now, cfg, shellSummary)

	type launch struct {
		st   tierSweepStage
		spec sweeprunner.Spec
	}
	var launches []launch
	d.tierSweepSeams.launch = func(_ context.Context, st tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
		launches = append(launches, launch{st: st, spec: spec})
		if err := sweeprunner.Write(spec.OutDir, runnerTestResult(spec, now)); err != nil {
			t.Fatalf("the fake launch writing a result: %v", err)
		}
		return tierSweepLaunch{exitCode: 0}
	}

	cycle := d.startDogCycle("tier_sweep")
	defer cycle.close()
	if !d.runTierSweepRig(context.Background(), cycle, "gastown", now) {
		t.Fatal("the cycle deferred; both stages ran and reported")
	}

	if len(launches) != 1 {
		t.Fatalf("launches = %d, want 1: only the container stage leaves the host", len(launches))
	}
	got := launches[0]
	if got.st.slot {
		t.Error("the launched stage still holds the container-gate slot; the runner's own engine means it takes none")
	}
	if want := []string{"integration", "race"}; !slices.Equal(got.st.tiers, want) {
		t.Errorf("launched tiers = %q, want %q", got.st.tiers, want)
	}
	if got.spec.Rig != "gastown" || got.spec.SHA != runnerTestSHA {
		t.Errorf("spec = %+v, want the rig and the tip the cycle checked out", got.spec)
	}
	if got.spec.Image != cfg.Image || got.spec.CPUs != cfg.CPUs || got.spec.MemoryGB != cfg.Memory ||
		got.spec.Jobs != cfg.Jobs || got.spec.Context != cfg.Context || got.spec.Dind != cfg.Dind {
		t.Errorf("spec = %+v, want the runner block's engine and limits", got.spec)
	}
	if !strings.HasPrefix(got.spec.OutDir, cfg.OutputRoot) {
		t.Errorf("spec.OutDir = %q, want it under the configured output root %q", got.spec.OutDir, cfg.OutputRoot)
	}
	if got.spec.RunID == "" || !strings.HasSuffix(got.spec.OutDir, got.spec.RunID) {
		t.Errorf("run id = %q, out dir = %q; want the run's own directory named after it", got.spec.RunID, got.spec.OutDir)
	}
	if want := filepath.Join(d.config.TownRoot, "gastown", ".repo.git"); got.spec.RepoDir != want {
		t.Errorf("spec.RepoDir = %q, want the rig's bare repository %q", got.spec.RepoDir, want)
	}

	st := tierSweepTestState(t, d, "gastown")
	integration := st.Tiers["integration"]
	if integration.Verdict != tierSweepGreen || integration.Passed != 66 || integration.Failed != 0 {
		t.Errorf("integration = %+v, want GREEN passed=66 from the result's own summary line", integration)
	}
	race := st.Tiers["race"]
	if race.Verdict != tierSweepRed || race.Failed != 1 || !slices.Contains(race.FailedNames, "./internal/cmd") {
		t.Errorf("race = %+v, want RED naming ./internal/cmd from the result's own summary line", race)
	}
	if want := filepath.Join(got.spec.OutDir, sweeprunner.LogsDirName); race.LogDir != want {
		t.Errorf("race log dir = %q, want the host run directory %q, not the engine's /out/logs", race.LogDir, want)
	}
	if !strings.HasSuffix(race.Log, filepath.Join("logs", "gastown", "integration.log")) {
		t.Errorf("race log = %q, want the stage log the daemon wrote", race.Log)
	}
	if out, err := os.ReadFile(race.Log); err != nil {
		t.Errorf("reading the stage log: %v", err)
	} else if !strings.Contains(string(out), "tier-sweep: race RED") {
		t.Errorf("stage log does not hold the result's summary line:\n%s", out)
	}
	if race.SlotWaitSeconds != 0 {
		t.Errorf("slot wait = %ds, want none: the runner holds no container-gate slot", race.SlotWaitSeconds)
	}
	if st.Tiers["shell"].Verdict != tierSweepGreen {
		t.Errorf("shell = %+v, want the host stage's verdict", st.Tiers["shell"])
	}
	if st.LastGreenSHA != "" {
		t.Errorf("LastGreenSHA = %q, want it held back by the RED race tier", st.LastGreenSHA)
	}

	var raceBeads, integrationBeads int
	for _, c := range bd.created {
		switch {
		case strings.HasPrefix(c.Title, tierSweepBeadPrefix("gastown", "race")):
			raceBeads++
		case strings.HasPrefix(c.Title, tierSweepBeadPrefix("gastown", "integration")):
			integrationBeads++
		}
	}
	if raceBeads != 1 || integrationBeads != 0 {
		t.Errorf("beads = %d race, %d integration; want one for the RED unit and none for the GREEN tier", raceBeads, integrationBeads)
	}
}

// A stage the runner ran puts the split of its wall time in the finished line,
// after the elapsed time (gt-qc72jj). The fake clock does not move, so the run
// started before the stage (lag 0s), its tests are its own ten minutes, and the
// tail is 0s; its RED race tier exits the stage 1. Mutation: drop the fold's
// timingNote or its Printf argument and this goes red.
func TestTierSweepLogsRunnerTimingNote(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, _ := runnerCycleDaemon(t, now, runnerTestConfig(t), "tier-sweep: shell GREEN passed=3 failed=0 skipped=0\n")
	var logs bytes.Buffer
	d.logger = log.New(&logs, "", 0)
	d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
		if err := sweeprunner.Write(spec.OutDir, runnerTestResult(spec, now)); err != nil {
			t.Fatalf("the fake launch writing a result: %v", err)
		}
		return tierSweepLaunch{exitCode: 0}
	}

	if !d.runTierSweep() {
		t.Fatal("runTierSweep deferred; want a verdict")
	}
	if want := "tier_sweep: gastown: integration finished (exit 1) in 0s (start lag 0s, tests 10m0s, tail 0s); last lines:"; !strings.Contains(logs.String(), want) {
		t.Errorf("log missing %q; got:\n%s", want, logs.String())
	}
}

// TestTierSweepSweptLineCoversACollectedResult: the swept total runs from the
// start of a result an earlier cycle collected, and the log names that start
// (gt-8eusd6).
func TestTierSweepSweptLineCoversACollectedResult(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, _ := runnerCycleDaemon(t, now, runnerTestConfig(t), "tier-sweep: shell GREEN passed=3 failed=0 skipped=0\n")
	var logs bytes.Buffer
	d.logger = log.New(&logs, "", 0)
	d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
		if err := sweeprunner.Write(spec.OutDir, runnerTestResult(spec, now)); err != nil {
			t.Fatalf("the fake launch writing a result: %v", err)
		}
		return tierSweepLaunch{exitCode: 0}
	}
	if !d.runTierSweep() {
		t.Fatal("runTierSweep deferred; want a verdict")
	}
	if want := "tier_sweep: gastown: integration: the result is from a run that started 10m0s before this stage; the swept total counts it"; !strings.Contains(logs.String(), want) {
		t.Errorf("log missing %q; got:\n%s", want, logs.String())
	}
	// The swept line closes its total after the shell tier list: ") in <total>".
	if want := ") in 10m0s\n"; !strings.Contains(logs.String(), want) {
		t.Errorf("swept line does not end in %q, so its total does not run from the result's start; got:\n%s", want, logs.String())
	}
}

// TestTierSweepNoteWritesTheStageLogLine: a tier's note is its own line in the stage output, and the tier keeps its failed names (gt-nl4xwr).
func TestTierSweepNoteWritesTheStageLogLine(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, spec, st, _ := runnerLauncher(t, &runnerFakeCmds{})
	res := runnerTestResult(spec, now)
	res.Tiers[1].Note = "the race detector needs more time"
	if got := d.tierSweepRunnerStageResult(st, spec, res, tierSweepLaunch{exitCode: -1}, now); !strings.Contains(got.output, "sweep-run: race: "+res.Tiers[1].Note+"\n") {
		t.Errorf("stage output does not hold the note:\n%s", got.output)
	}
	if converted, err := sweeprunner.ToTierResults(res); err != nil {
		t.Fatalf("ToTierResults: %v", err)
	} else if want := []string{"./internal/cmd"}; !slices.Equal(converted["race"].FailedNames, want) {
		t.Errorf("race failed names = %q, want %q unchanged by the note", converted["race"].FailedNames, want)
	}
}

// A stage whose own budget passes with no result judged nothing: it is RED with
// the runner's own reason, never GREEN, and the run it waited on is taken down
// so its containers, network and volume are not left behind (gt-z4ppb).
func TestTierSweepRunnerBudgetWithNoResultTearsDown(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, _ := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
	var stops int
	d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
		return tierSweepLaunch{exitCode: 0, stop: func() { stops++ }}
	}
	// The budget has passed: the run shows no result at the stage's first look.
	d.tierSweepSeams.budgetTimer = runnerBudgetSpent
	st := tierSweepStage{tiers: []string{"integration", "race"}, slot: true, rig: "gastown", tested: runnerTestSHA, budget: time.Minute}

	res := d.tierSweepRunStage(context.Background(), t.TempDir(), st)
	if res.ran != true || res.reason != tierSweepRunnerNoResult {
		t.Fatalf("stage result = %+v, want it run and RED with reason %q", res, tierSweepRunnerNoResult)
	}
	if !res.timedOut {
		t.Error("the stage did not report its own budget as the end of the wait; the cycle would defer instead of taking the RED")
	}
	if res.exitCode == 0 {
		t.Error("exit code 0 with no result; a tier with no verdict line must never read as GREEN")
	}
	if stops != 1 {
		t.Errorf("the run's teardown ran %d times, want once: the budget is a verdict about the run", stops)
	}
}

// A cycle that ends the wait takes no verdict: the run keeps going in its
// containers, so the stage reports that it did not run and the cycle defers it.
// Its teardown must not run, or the restart the cycle is preparing for would cut
// the very run that is supposed to survive it (gt-z4ppb).
func TestTierSweepRunnerCycleCancelLeavesTheRunAlive(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, _ := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
	var launches, stops, commands int
	d.execCmd = func(*exec.Cmd) ([]byte, []byte, error) {
		commands++
		return nil, nil, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, _ sweeprunner.Spec) tierSweepLaunch {
		launches++
		// The daemon begins its shutdown while the run is going.
		cancel()
		return tierSweepLaunch{exitCode: 0, stop: func() { stops++ }}
	}
	st := tierSweepStage{tiers: []string{"integration", "race"}, slot: true, rig: "gastown", tested: runnerTestSHA, budget: time.Hour}

	res := d.tierSweepRunStage(ctx, t.TempDir(), st)
	if res.ran {
		t.Errorf("stage result = %+v, want it not run: a canceled cycle judged nothing", res)
	}
	if !errors.Is(res.err, context.Canceled) {
		t.Fatalf("stage err = %v, want the cycle's own cancellation", res.err)
	}
	if launches != 1 {
		t.Fatalf("launches = %d, want 1", launches)
	}
	if stops != 0 {
		t.Error("the stage tore the run down on a cycle cancel; the containers are what keeps the run going")
	}
	if commands != 0 {
		t.Errorf("commands ran %d times, want none: the run's teardown must not run on a cycle cancel", commands)
	}
}

// The run survives the cycle, so the next cycle must adopt it: the same rig, sha
// and tiers name the same run directory, a record there says it is going, and a
// result written while no cycle was watching folds as a host stage's verdicts
// would. Starting a second engine beside it would run the suite twice on one
// host (gt-z4ppb).
func TestTierSweepRunnerNextCycleAdoptsTheRunAndReadsItsResult(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, _ := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
	var launches, fakeStops int
	var teardowns []string
	d.execCmd = func(cmd *exec.Cmd) ([]byte, []byte, error) {
		teardowns = append(teardowns, strings.Join(cmd.Args, " "))
		return nil, nil, nil
	}
	var launched sweeprunner.Spec
	ctx, cancel := context.WithCancel(context.Background())
	d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
		launches++
		launched = spec
		cancel()
		return tierSweepLaunch{exitCode: 0, stop: func() { fakeStops++ }}
	}
	// The first cycle's wait can end only by the cancel: its budget does not pass.
	d.tierSweepSeams.budgetTimer = runnerBudgetNeverEnds
	st := tierSweepStage{tiers: []string{"integration", "race"}, slot: true, rig: "gastown", tested: runnerTestSHA, budget: time.Minute}

	if first := d.tierSweepRunStage(ctx, t.TempDir(), st); !errors.Is(first.err, context.Canceled) {
		t.Fatalf("first cycle = %+v, want it canceled while the run went", first)
	}
	// The run finishes while the second cycle waits on it, not before: a result
	// already on the host is read without adopting anything. The result lands as
	// the wait begins, so its first look reads it. A second cycle that did not
	// adopt the run launches a second one, which the launch count below refuses.
	d.tierSweepSeams.budgetTimer = func(time.Duration) (<-chan time.Time, func()) {
		if err := sweeprunner.Write(launched.OutDir, runnerTestResult(launched, now)); err != nil {
			t.Errorf("writing the run's result: %v", err)
		}
		return runnerBudgetSpent(0)
	}

	second := d.tierSweepRunStage(context.Background(), t.TempDir(), st)
	if launches != 1 {
		t.Fatalf("launches = %d, want 1: the second cycle adopted the run instead of starting a second engine", launches)
	}
	if fakeStops != 0 {
		t.Errorf("the adopted run's launcher teardown ran %d times; the second cycle launched nothing to tear down", fakeStops)
	}
	if !second.ran || second.exitCode != tierSweepRedExit {
		t.Fatalf("second cycle = %+v, want it run and RED from the race tier's summary", second)
	}
	if !strings.Contains(second.output, "tier-sweep: integration GREEN") || !strings.Contains(second.output, "tier-sweep: race RED") {
		t.Errorf("folded output does not hold the result's summary lines:\n%s", second.output)
	}
	// The run is taken down once, after its result was read.
	if len(teardowns) != 4 {
		t.Errorf("teardown steps = %d, want the plan's four: %q", len(teardowns), teardowns)
	}
	for _, argv := range teardowns {
		if strings.Contains(argv, "run -d") {
			t.Errorf("a start step (%q) ran in the adopting cycle", argv)
		}
	}
	if _, err := os.Stat(filepath.Join(launched.OutDir, tierSweepRunnerRecordName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("launch record still present after the run was taken down (stat err = %v)", err)
	}
}

// A result that arrives torn judged nothing: the integration and race tiers are
// RED with the runner's own reason, never GREEN, and the teardown still runs so
// the containers are not left behind (gt-z4ppb).
func TestTierSweepRunnerMissingResultIsRed(t *testing.T) {
	t.Parallel()

	t.Run("a torn result", func(t *testing.T) {
		t.Parallel()
		now := atHour(time.Now(), 15)
		d, bd := runnerCycleDaemon(t, now, runnerTestConfig(t), "tier-sweep: shell GREEN passed=3 failed=0 skipped=0\n")
		d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
			if err := os.WriteFile(filepath.Join(spec.OutDir, sweeprunner.ResultFileName), []byte(`{"version":1,"rig":"gastown","sha":"`), 0o600); err != nil {
				t.Fatalf("the fake writing a torn result: %v", err)
			}
			return tierSweepLaunch{exitCode: 0}
		}
		cycle := d.startDogCycle("tier_sweep")
		defer cycle.close()
		if !d.runTierSweepRig(context.Background(), cycle, "gastown", now) {
			t.Fatal("the cycle deferred; a torn result is a verdict, not an unfinished run")
		}

		st := tierSweepTestState(t, d, "gastown")
		for _, tier := range []string{"integration", "race"} {
			ts, ok := st.Tiers[tier]
			if !ok {
				t.Fatalf("tiers = %+v, want %s judged", st.Tiers, tier)
			}
			if ts.Verdict != tierSweepRed {
				t.Errorf("%s = %+v, want RED: the run's result could not be read", tier, ts)
			}
			if !slices.Contains(ts.FailedNames, tierSweepRunnerNoResult) {
				t.Errorf("%s failed names = %q, want %q", tier, ts.FailedNames, tierSweepRunnerNoResult)
			}
		}
		if st.LastGreenSHA != "" {
			t.Errorf("LastGreenSHA = %q, want it held back by a result the sweep never read", st.LastGreenSHA)
		}
		var filed int
		for _, c := range bd.created {
			if strings.Contains(c.Title, tierSweepRunnerNoResult) {
				filed++
			}
		}
		if filed != 0 {
			t.Errorf("beads naming the runner reason = %d, want none: a result the sweep never read names no failing unit (gt-856oaq)", filed)
		}
	})
}

// A runner the daemon cannot launch is refused, never replaced by the host
// path: a sweep run on the host would answer for a machine the operator took
// the tiers off (gt-z4ppb).
func TestTierSweepRunnerRefusesWhatItCannotLaunch(t *testing.T) {
	t.Parallel()

	t.Run("a spec no backend can render", func(t *testing.T) {
		t.Parallel()
		now := atHour(time.Now(), 15)
		cfg := runnerTestConfig(t)
		// Built in code rather than decoded, so the config's own range check
		// never ran: the spec's Validate is the authority the daemon renders
		// through.
		cfg.CPUs = 0
		d, _ := runnerCycleDaemon(t, now, cfg, "")
		st := tierSweepStage{tiers: []string{"integration", "race"}, slot: true, rig: "gastown", tested: runnerTestSHA, budget: time.Millisecond}

		res := d.tierSweepRunStage(context.Background(), t.TempDir(), st)
		if !res.ran || res.reason == "" || !strings.Contains(res.reason, "spec.cpus") {
			t.Fatalf("stage result = %+v, want it RED naming spec.cpus", res)
		}
	})

	t.Run("an unknown backend", func(t *testing.T) {
		t.Parallel()
		cfg := runnerTestConfig(t)
		if _, err := tierSweepRunnerBackend(cfg.Backend); err != nil {
			t.Fatalf("tierSweepRunnerBackend(%q) = %v", cfg.Backend, err)
		}
		_, err := tierSweepRunnerBackend("podman")
		if err == nil || !strings.Contains(err.Error(), config.TierSweepRunnerDocker) {
			t.Fatalf("tierSweepRunnerBackend(podman) = %v, want it refused naming the backends there are", err)
		}
	})
}

// TestTierSweepRunnerSpec_TakesASlotStage pins which stages the configured
// runner takes: a slot stage leaves the host whatever command its tree runs,
// because cmd/sweep-run runs that command in the container. A slot stage with no
// runner block, and a stage that starts no container, stay on the host. Dropping
// the slot check turns the first row red (gt-rhwx1).
func TestTierSweepRunnerSpec_TakesASlotStage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		runner bool // whether the patrol config names a runner block
		stage  tierSweepStage
		wantOK bool
	}{
		{
			name:   "a slot stage with a runner block is rendered",
			runner: true,
			stage:  tierSweepStage{tiers: []string{"integration", "race"}, slot: true, rig: "devops", tested: runnerTestSHA},
			wantOK: true,
		},
		{
			name:  "a slot stage with no runner block stays on the host",
			stage: tierSweepStage{tiers: []string{"integration", "race"}, slot: true, rig: "devops", tested: runnerTestSHA},
		},
		{
			name:   "a stage that starts no container stays on the host",
			runner: true,
			stage:  tierSweepStage{tiers: []string{"shell"}, rig: "devops", tested: runnerTestSHA},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, _, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "devops")
			var cfg *config.TierSweepRunnerConfig
			if tc.runner {
				cfg = runnerTestConfig(t)
				d.patrolConfig.Patrols.TierSweep.Runner = cfg
			}

			spec, ok, err := d.tierSweepRunnerSpec(tc.stage)
			if err != nil {
				t.Fatalf("tierSweepRunnerSpec = %v, want no error", err)
			}
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if spec.Rig != tc.stage.rig || spec.SHA != runnerTestSHA || !slices.Equal(spec.Tiers, tc.stage.tiers) {
				t.Errorf("spec = %+v, want the stage's rig %s, sha %s and tiers %q", spec, tc.stage.rig, runnerTestSHA, tc.stage.tiers)
			}
			if spec.Image != cfg.Image {
				t.Errorf("spec.Image = %q, want the runner block's image %q", spec.Image, cfg.Image)
			}
		})
	}
}

// TestTierSweepShellStageGoesToTheRunnerWhenEnabled: runner.shell is the
// opt-in that sends the shell stage to the runner. With it set the stage is
// launched, and the result's shell summary and exit are recorded exactly as
// the integration and race results are; without it the stage runs on the host
// and the host runner's summary is what the record holds (gt-b0mwr).
func TestTierSweepShellStageGoesToTheRunnerWhenEnabled(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	const (
		hostShell   = "tier-sweep: shell GREEN passed=3 failed=0 skipped=0 (logs /out/host-logs)\n"
		foldedShell = "tier-sweep: shell RED passed=2 failed=1 skipped=0 failed: scripts/a_test.sh (logs /out/logs) in 1m1s"
		otherTiers  = "tier-sweep: integration GREEN passed=5 failed=0 skipped=0 (logs /out/logs) in 1m\ntier-sweep: race GREEN passed=2 failed=0 skipped=0 (logs /out/logs) in 1m\n"
	)
	for _, tc := range []struct {
		name           string
		shell          bool
		wantOffHost    bool
		wantVerdict    string
		wantPassed     int
		wantFailedName string
	}{
		{name: "enabled", shell: true, wantOffHost: true, wantVerdict: tierSweepRed, wantPassed: 2, wantFailedName: "scripts/a_test.sh"},
		{name: "disabled", shell: false, wantOffHost: false, wantVerdict: tierSweepGreen, wantPassed: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := runnerTestConfig(t)
			cfg.Shell = tc.shell
			d, _ := runnerCycleDaemon(t, now, cfg, hostShell)
			var launched []sweeprunner.Spec
			d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
				launched = append(launched, spec)
				if err := sweeprunner.Write(spec.OutDir, sweeprunner.Result{
					Rig:      spec.Rig,
					SHA:      spec.SHA,
					Started:  now.Add(-time.Minute),
					Finished: now,
					Runner:   sweeprunner.Runner{Backend: config.TierSweepRunnerDocker, Image: spec.Image, CPUs: spec.CPUs},
					Tiers:    []sweeprunner.Tier{{Tier: "shell", Summary: foldedShell}},
				}); err != nil {
					t.Fatalf("the fake launch writing a result: %v", err)
				}
				return tierSweepLaunch{exitCode: 0}
			}
			// The integration stage is answered on the host so only the shell
			// stage can reach the launcher; the shell stage takes the production
			// dispatch when runner.shell sends it off the host.
			d.tierSweepSeams.run = func(ctx context.Context, dir string, st tierSweepStage) tierSweepStageResult {
				if !st.shell {
					return tierSweepStageResult{output: otherTiers, exitCode: 0, ran: true}
				}
				// Which branch the stage takes is the production dispatch's
				// call, not this test's expectation: only the host step's
				// execution is stubbed below, because a unit test starts no
				// process.
				if _, offHost, err := d.tierSweepRunnerSpec(st); err != nil || offHost {
					return d.tierSweepRunStage(ctx, dir, st)
				}
				return tierSweepStageResult{output: hostShell, exitCode: 0, ran: true}
			}

			stages := tierSweepStages("gastown")
			shellIdx := slices.IndexFunc(stages, func(st tierSweepStage) bool { return st.shell })
			if shellIdx < 0 {
				t.Fatal("tierSweepStages has no stage with shell set")
			}
			shellStage := stages[shellIdx]
			shellStage.tested = runnerTestSHA
			_, offHost, err := d.tierSweepRunnerSpec(shellStage)
			if err != nil {
				t.Fatalf("tierSweepRunnerSpec of the shell stage = %v", err)
			}
			if offHost != tc.wantOffHost {
				t.Fatalf("the shell stage off the host = %v, want %v with runner.shell %v", offHost, tc.wantOffHost, tc.shell)
			}

			cycle := d.startDogCycle("tier_sweep")
			defer cycle.close()
			if !d.runTierSweepRig(context.Background(), cycle, "gastown", now) {
				t.Fatal("the cycle deferred; both stages ran and reported")
			}

			if tc.wantOffHost {
				if len(launched) != 1 {
					t.Fatalf("launches = %d, want 1: the shell stage leaves the host", len(launched))
				}
				if want := []string{"shell"}; !slices.Equal(launched[0].Tiers, want) {
					t.Errorf("launched tiers = %q, want %q", launched[0].Tiers, want)
				}
			} else if len(launched) != 0 {
				t.Fatalf("launches = %d, want none: runner.shell is off", len(launched))
			}

			shell := tierSweepTestState(t, d, "gastown").Tiers["shell"]
			if shell.Verdict != tc.wantVerdict || shell.Passed != tc.wantPassed {
				t.Errorf("shell = %+v, want %s passed=%d", shell, tc.wantVerdict, tc.wantPassed)
			}
			if tc.wantFailedName != "" && !slices.Contains(shell.FailedNames, tc.wantFailedName) {
				t.Errorf("shell failed names = %q, want %q from the result's summary", shell.FailedNames, tc.wantFailedName)
			}
		})
	}
}

// TestTierSweepRunnerStageLaunchesAndFoldsAScriptStage drives the stage
// dispatch a cycle calls: a slot stage with a runner configured leaves the host,
// its launch is handed the stage, and the run's result folds into the summary
// lines and RED exit the cycle records. The context is canceled first so that,
// with the slot check dropped, the stage falls to the host gate and that gate
// refuses its slot at once instead of waiting on the town's real one: the launch
// count is then what goes red (gt-rhwx1).
func TestTierSweepRunnerStageLaunchesAndFoldsAScriptStage(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, _ := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
	var (
		launches int
		launched tierSweepStage
	)
	d.tierSweepSeams.launch = func(_ context.Context, st tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
		launches++
		launched = st
		if err := sweeprunner.Write(spec.OutDir, runnerTestResult(spec, now)); err != nil {
			t.Fatalf("the fake launch writing a result: %v", err)
		}
		return tierSweepLaunch{exitCode: 0}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	st := tierSweepStage{tiers: []string{"integration", "race"}, slot: true, rig: "gastown", tested: runnerTestSHA, budget: time.Minute}
	res := d.tierSweepRunStage(ctx, t.TempDir(), st)
	if launches != 1 {
		t.Fatalf("launches = %d, want 1: a slot stage a runner is configured for leaves the host", launches)
	}
	if !slices.Equal(launched.tiers, st.tiers) {
		t.Errorf("launched stage tiers = %q, want %q", launched.tiers, st.tiers)
	}
	if !res.ran || res.exitCode != tierSweepRedExit {
		t.Fatalf("stage result = %+v, want it run and RED from the race tier's summary", res)
	}
	if !strings.Contains(res.output, "tier-sweep: integration GREEN") || !strings.Contains(res.output, "tier-sweep: race RED") {
		t.Errorf("folded output does not hold the result's summary lines:\n%s", res.output)
	}
}

// A stage that asked for no tier judged nothing: it starts no run and folds no
// result, and an empty fold never reads as a clean sweep of nothing (gt-z4ppb).
func TestTierSweepRunnerNoTiersIsRed(t *testing.T) {
	t.Parallel()

	t.Run("the stage starts nothing", func(t *testing.T) {
		t.Parallel()
		d, _ := runnerCycleDaemon(t, atHour(time.Now(), 15), runnerTestConfig(t), "")
		launched := false
		d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
			launched = true
			return tierSweepLaunch{exitCode: 0}
		}
		st := tierSweepStage{slot: true, rig: "gastown", tested: runnerTestSHA, budget: time.Second}

		res := d.tierSweepRunStage(context.Background(), t.TempDir(), st)
		if res.reason != tierSweepRunnerNoResult || !strings.Contains(res.output, "no tiers asked for") {
			t.Fatalf("stage result = %+v, want RED with reason %q naming that no tier was asked for", res, tierSweepRunnerNoResult)
		}
		if launched {
			t.Error("a stage that asked for no tier launched a run")
		}
		if res.exitCode == 0 {
			t.Error("exit code 0 with no tier; the cycle would record a clean sweep of nothing")
		}
	})

	t.Run("the fold refuses one", func(t *testing.T) {
		t.Parallel()
		now := atHour(time.Now(), 15)
		d, _ := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
		spec, ok, err := d.tierSweepRunnerSpec(tierSweepStage{tiers: []string{"integration"}, slot: true, rig: "gastown", tested: runnerTestSHA})
		if err != nil || !ok {
			t.Fatalf("spec = %+v, ok = %v, err = %v; want the runner to take the stage", spec, ok, err)
		}

		res := d.tierSweepRunnerStageResult(tierSweepStage{rig: "gastown", tested: runnerTestSHA}, spec, runnerTestResult(spec, now), tierSweepLaunch{exitCode: -1}, now)
		if res.reason != tierSweepRunnerNoResult || !strings.Contains(res.output, "no tiers asked for") {
			t.Fatalf("folded stage result = %+v, want RED naming that no tier was asked for", res)
		}
		if res.exitCode == 0 {
			t.Error("exit code 0 for a fold of no tier; an empty fold must not read as GREEN")
		}
	})
}

// runnerFakeCmds answers the launcher's commands without starting a process. It
// records each command's argv and whether the context it was bound to was
// already canceled: exec calls Cancel when that context is done, so calling it
// reports the same thing.
type runnerFakeCmds struct {
	ran     []string
	ctxDone []bool
	// stdin is what each command read from its input, nil for one that read none.
	stdin  [][]byte
	answer func(argv []string) (stdout, stderr []byte, err error)
}

func (f *runnerFakeCmds) run(cmd *exec.Cmd) ([]byte, []byte, error) {
	f.ran = append(f.ran, strings.Join(cmd.Args, " "))
	f.ctxDone = append(f.ctxDone, cmd.Cancel != nil && cmd.Cancel() != nil)
	var in []byte
	if cmd.Stdin != nil {
		in, _ = io.ReadAll(cmd.Stdin) // the launcher's input is a bytes.Reader, which never fails
	}
	f.stdin = append(f.stdin, in)
	if f.answer != nil {
		return f.answer(cmd.Args)
	}
	return nil, nil, nil
}

// runnerLauncher is a daemon with a runner block whose launcher runs no
// process: every step answers through cmds. It returns the Spec and stage the
// launcher is driven with.
func runnerLauncher(t *testing.T, cmds *runnerFakeCmds) (*Daemon, sweeprunner.Spec, tierSweepStage, *bytes.Buffer) {
	t.Helper()
	d, _, _, logs := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.patrolConfig.Patrols.TierSweep.Runner = runnerTestConfig(t)
	d.execCmd = cmds.run
	st := tierSweepStage{tiers: []string{"integration", "race"}, slot: true, rig: "gastown", tested: runnerTestSHA, budget: time.Hour}
	spec, ok, err := d.tierSweepRunnerSpec(st)
	if err != nil || !ok {
		t.Fatalf("spec = %+v, ok = %v, err = %v; want the runner to take the stage", spec, ok, err)
	}
	return d, spec, st, logs
}

// The production launcher, driven step by step through the daemon's command
// seam: a start that fails still hands back the teardown, a teardown that fails
// is logged rather than returned, and the teardown outlives the context the run
// was launched under (gt-z4ppb).
func TestTierSweepRunnerLauncher(t *testing.T) {
	t.Parallel()

	t.Run("a start step that fails still returns the teardown", func(t *testing.T) {
		t.Parallel()
		cmds := &runnerFakeCmds{answer: func(argv []string) ([]byte, []byte, error) {
			if slices.Contains(argv, "network") {
				return nil, []byte("Error: cannot create network\n"), errors.New("exit status 1")
			}
			return nil, nil, nil
		}}
		d, spec, st, _ := runnerLauncher(t, cmds)

		started := d.tierSweepLaunchRunner(context.Background(), st, spec)
		if started.err == nil || !strings.Contains(started.err.Error(), "did not start") {
			t.Fatalf("launch = %+v, want the failed start reported", started)
		}
		if started.stop == nil {
			t.Fatal("a failed start returned no teardown; a network or volume an earlier step made would be left behind")
		}
		if len(cmds.ran) != 1 {
			t.Fatalf("steps run = %q, want only the one that failed", cmds.ran)
		}
		started.stop()
		if len(cmds.ran) != 5 {
			t.Fatalf("steps run = %q, want the failed start and the plan's four teardown steps", cmds.ran)
		}
		for _, argv := range cmds.ran[1:] {
			if !strings.Contains(argv, "rm") {
				t.Errorf("step %q ran after the failed start; only the plan's teardown may", argv)
			}
		}
	})

	t.Run("a teardown step that fails is logged, not returned", func(t *testing.T) {
		t.Parallel()
		cmds := &runnerFakeCmds{answer: func(argv []string) ([]byte, []byte, error) {
			if slices.Contains(argv, "rm") {
				return nil, []byte("Error: No such container: gt-sweep-gastown-x\n"), errors.New("exit status 1")
			}
			return nil, nil, nil
		}}
		d, spec, st, logs := runnerLauncher(t, cmds)

		started := d.tierSweepLaunchRunner(context.Background(), st, spec)
		if started.err != nil || started.stop == nil {
			t.Fatalf("launch = %+v, want it started with a teardown", started)
		}
		started.stop()
		if !strings.Contains(logs.String(), "removing the run's objects") {
			t.Errorf("the failed teardown was not logged:\n%s", logs.String())
		}
		if !strings.Contains(logs.String(), "No such container") {
			t.Errorf("the log does not hold the teardown's last lines:\n%s", logs.String())
		}
	})

	t.Run("a nil runner block is refused", func(t *testing.T) {
		t.Parallel()
		cmds := &runnerFakeCmds{}
		d, spec, st, _ := runnerLauncher(t, cmds)
		d.patrolConfig.Patrols.TierSweep.Runner = nil

		started := d.tierSweepLaunchRunner(context.Background(), st, spec)
		if started.err == nil || !strings.Contains(started.err.Error(), "no runner is configured") {
			t.Fatalf("launch = %+v, want it refused naming the missing runner block", started)
		}
		if started.stop != nil {
			t.Error("nothing was made, so there is nothing to tear down")
		}
		if len(cmds.ran) != 0 {
			t.Errorf("steps run = %q, want none: a runner that is not configured cannot launch", cmds.ran)
		}
	})

	t.Run("the teardown outlives the context it was launched under", func(t *testing.T) {
		t.Parallel()
		cmds := &runnerFakeCmds{}
		d, spec, st, _ := runnerLauncher(t, cmds)
		ctx, cancel := context.WithCancel(context.Background())

		started := d.tierSweepLaunchRunner(ctx, st, spec)
		if started.err != nil || started.stop == nil {
			t.Fatalf("launch = %+v, want it started with a teardown", started)
		}
		launched := len(cmds.ran)
		// The cycle ends the wait; the containers still have to come down.
		cancel()
		started.stop()
		if got := len(cmds.ran) - launched; got != 4 {
			t.Fatalf("teardown steps = %d, want the plan's four after the caller's context was canceled: %q", got, cmds.ran[launched:])
		}
		for i, argv := range cmds.ran[launched:] {
			if cmds.ctxDone[launched+i] {
				t.Errorf("teardown step %q ran on a canceled context", argv)
			}
		}
	})
}

// The two names the config declares are the names sweeprunner's backends
// answer to, so a rename in either package cannot leave the config naming an
// engine the daemon does not build (gt-z4ppb).
func TestTierSweepRunnerBackendNamesAgreeWithTheRunner(t *testing.T) {
	t.Parallel()
	for _, name := range []string{config.TierSweepRunnerDocker, config.TierSweepRunnerKubernetes} {
		if name != (sweeprunner.Docker{}).Name() && name != (sweeprunner.Kubernetes{}).Name() {
			t.Errorf("config names backend %q, which no sweeprunner backend answers to", name)
		}
	}
	if backend, err := tierSweepRunnerBackend(config.TierSweepRunnerDocker); err != nil || backend.Name() != config.TierSweepRunnerDocker {
		t.Errorf("tierSweepRunnerBackend(%q) = %v, %v; want the backend named %q", config.TierSweepRunnerDocker, backend, err, config.TierSweepRunnerDocker)
	}
}

// The launch record is what keeps a second cycle from starting a second engine
// beside a live run, so every way it can fail to be written or read has an
// answer: a record that cannot be read is an error, never "no run", and a stage
// that finds one stops instead of launching (gt-z4ppb).
func TestTierSweepRunnerLaunchRecord(t *testing.T) {
	t.Parallel()

	t.Run("a write names its run", func(t *testing.T) {
		t.Parallel()
		err := tierSweepWriteRunnerRecord(t.TempDir(), tierSweepRunnerRecord{Started: time.Now()})
		if err == nil || !strings.Contains(err.Error(), "names no run") {
			t.Fatalf("writing a record with no run id = %v, want it refused", err)
		}
	})

	t.Run("a write into a missing directory fails", func(t *testing.T) {
		t.Parallel()
		err := tierSweepWriteRunnerRecord(filepath.Join(t.TempDir(), "gone"), tierSweepRunnerRecord{RunID: "run", Started: time.Now()})
		if err == nil || !strings.Contains(err.Error(), "writing") {
			t.Fatalf("writing into a directory that is not there = %v, want the write error", err)
		}
	})

	t.Run("a torn record is an error, not a missing one", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, tierSweepRunnerRecordName), []byte(`{"run_id":`), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := tierSweepReadRunnerRecord(dir)
		if err == nil || errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "reading") {
			t.Fatalf("reading a torn record = %v, want a read error that is not \"no record\"", err)
		}
	})

	t.Run("a record naming no run is refused", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, tierSweepRunnerRecordName), []byte(`{"run_id":""}`), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := tierSweepReadRunnerRecord(dir)
		if err == nil || !strings.Contains(err.Error(), "names no run") {
			t.Fatalf("reading a record that names no run = %v, want it refused", err)
		}
	})

	t.Run("a missing record is not an error", func(t *testing.T) {
		t.Parallel()
		if _, err := tierSweepReadRunnerRecord(t.TempDir()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("reading a missing record = %v, want fs.ErrNotExist", err)
		}
	})

	t.Run("the stage refuses a torn record instead of launching", func(t *testing.T) {
		t.Parallel()
		d, _ := runnerCycleDaemon(t, atHour(time.Now(), 15), runnerTestConfig(t), "")
		launched := false
		d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
			launched = true
			return tierSweepLaunch{exitCode: 0}
		}
		st := tierSweepStage{tiers: []string{"integration", "race"}, slot: true, rig: "gastown", tested: runnerTestSHA, budget: time.Second}
		spec, ok, err := d.tierSweepRunnerSpec(st)
		if err != nil || !ok {
			t.Fatalf("spec = %+v, ok = %v, err = %v; want the runner to take the stage", spec, ok, err)
		}
		if err := os.MkdirAll(spec.OutDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(spec.OutDir, tierSweepRunnerRecordName), []byte(`{`), 0o600); err != nil {
			t.Fatal(err)
		}

		res := d.tierSweepRunStage(context.Background(), t.TempDir(), st)
		if res.reason != tierSweepRunnerNoResult {
			t.Fatalf("stage result = %+v, want RED with reason %q", res, tierSweepRunnerNoResult)
		}
		if launched {
			t.Error("a stage that could not read the run's record launched a second engine beside it")
		}
	})
}

// runnerKubernetesDaemon is a daemon whose runner block names the Kubernetes
// backend, with the Spec of the stage it runs. It sets no command seam: the test
// does, because the answers depend on the Spec.
func runnerKubernetesDaemon(t *testing.T, now time.Time) (*Daemon, sweeprunner.Spec, tierSweepStage) {
	t.Helper()
	d, _, _, _ := newTierSweepDaemon(t, now, "gastown")
	cfg := runnerTestConfig(t)
	cfg.Backend = config.TierSweepRunnerKubernetes
	d.patrolConfig.Patrols.TierSweep.Runner = cfg
	// The budget has passed, so a run whose result is never copied is judged RED
	// at its first look; the copy path reads its result without waiting on it.
	// A test that polls through a failed read sets runnerBudgetNeverEnds.
	d.tierSweepSeams.budgetTimer = runnerBudgetSpent
	// A run deferred behind a foreign Job past its budget escalates (gt-pihhr4);
	// the fake notifier takes that delivery, so no runner test reaches the real
	// one and waits on it.
	d.notifier = notifyfake.New()
	st := tierSweepStage{tiers: []string{"integration", "race"}, slot: true, rig: "gastown", tested: runnerTestSHA, budget: time.Second}
	spec, ok, err := d.tierSweepRunnerSpec(st)
	if err != nil || !ok {
		t.Fatalf("spec = %+v, ok = %v, err = %v; want the runner to take the stage", spec, ok, err)
	}
	return d, spec, st
}

// runnerCluster answers the kubectl commands one Kubernetes run makes. The Job
// prints status when it is asked: statusErr fails every read, and flakyStatus
// fails only the first that many. The sync guard's listing of the Jobs answers
// jobs, or fails when jobsErr is set. A copy writes result into the directory
// it names, fails the way kubectl does when the claim holds no result, or
// succeeds and writes nothing when skipWrite is set; failCopy fails the copy out
// of the output claim outright, and failSyncCopy the copy into the repo claim.
// noLogs fails the logs copy the way kubectl does when the run wrote none.
// failSyncCreate fails the sync pod's create the way a concurrent sync's does,
// with AlreadyExists. failApply is the 1-based apply that fails, 0 for none: 1
// is the repo claim, 2 the output claim, 3 the Job and 4 the reader pod.
// failWait fails the reader pod's readiness wait, not the sync pod's.
// priority answers the priority preflight's listing instead of the healthy one,
// so a cycle can be driven from a protected pod the sweep outranks to a healthy
// cluster and back. progress is what the Progress step prints, and failProgress
// fails that step; failProgressN fails only the first that many Progress
// execs; progressStderr is the stderr that failure prints, defaulting
// to a kubectl exec error when nil. An exec is the only command that step runs.
// goingReads answers the first that many status reads with no status: the run is
// still going.
type runnerCluster struct {
	t           *testing.T
	status      string
	statusErr   bool
	flakyStatus int
	statusReads int
	goingReads  int
	// runnerExit is the run pod read's stdout (the runner container's exit code, empty while it runs); runnerExitErr fails that read; runnerReads counts it, not as a status read.
	runnerExit    string
	runnerExitErr bool
	runnerReads   int
	jobs          string
	jobsErr       bool
	// capacity answers the capacity preflight; empty is runnerGoldenCapacity,
	// the live listing with a node enlarged to hold the default block, so a
	// test about the launch itself is not declined for want of room.
	capacity       string
	result         *sweeprunner.Result
	skipWrite      bool
	failCopy       bool
	noLogs         bool
	failSyncCopy   bool
	failSyncCreate bool
	failRevParse   bool
	failWait       bool
	failApply      int
	applies        int
	priority       []byte
	progress       []byte
	failProgress   bool
	failProgressN  int
	progressReads  int
	progressStderr []byte
}

// goldenListing reads a live-cluster fixture the sweep's guards were captured
// against: what the API printed on the control cluster, not a shape a test
// wrote.
func goldenListing(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "sweeprunner", "testdata", "live-cluster", name))
	if err != nil {
		t.Fatalf("reading the live-cluster listing %s: %v", name, err)
	}
	return data
}

// withNodeAllocatable returns a capacity listing with every node's allocatable
// cpu and memory replaced (an empty value leaves the field as the listing
// printed it), so a test reaches a capacity branch from the live listing's real
// pods rather than from a node shape no API printed.
func withNodeAllocatable(t *testing.T, listing []byte, cpu, memory string) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(listing))
	dec.UseNumber()
	var document map[string]any
	if err := dec.Decode(&document); err != nil {
		t.Fatalf("decoding the capacity listing: %v", err)
	}
	items, _ := document["items"].([]any)
	nodes := 0
	for _, item := range items {
		object, _ := item.(map[string]any)
		if object["kind"] != "Node" {
			continue
		}
		status, _ := object["status"].(map[string]any)
		allocatable, _ := status["allocatable"].(map[string]any)
		if allocatable == nil {
			continue
		}
		if cpu != "" {
			allocatable["cpu"] = cpu
		}
		if memory != "" {
			allocatable["memory"] = memory
		}
		nodes++
	}
	if nodes == 0 {
		t.Fatal("the capacity listing names no node with an allocatable")
	}
	out, err := json.Marshal(document)
	if err != nil {
		t.Fatalf("encoding the capacity listing: %v", err)
	}
	return out
}

// runnerGoldenCapacity is the live cluster's own capacity listing, its node
// enlarged so the default runner block's Job (8 CPU, 24 GiB with dind) and the
// control plane's headroom fit: the pods, their quantities and every other
// field stay what the API printed. The captured node (5790m and 9488Mi free
// once its pods count) is too small for the default block, so a test about the
// launch itself needs the room.
func runnerGoldenCapacity(t *testing.T) []byte {
	t.Helper()
	return withNodeAllocatable(t, goldenListing(t, "capacity-listing.json"), "18", "64Gi")
}

func (c *runnerCluster) answer(argv []string) ([]byte, []byte, error) {
	switch {
	case slices.Contains(argv, "get") && slices.Contains(argv, "pods,priorityclasses"):
		if c.priority != nil {
			return c.priority, nil, nil
		}
		return goldenListing(c.t, "priority-listing.json"), nil, nil
	case slices.Contains(argv, "get") && slices.Contains(argv, "jobs"):
		if c.jobsErr {
			return nil, []byte("Error from server (Forbidden): jobs.batch is forbidden\n"), errors.New("exit status 1")
		}
		return []byte(c.jobs), nil, nil
	case slices.Contains(argv, "get") && slices.Contains(argv, "nodes,pods"):
		if c.capacity != "" {
			return []byte(c.capacity), nil, nil
		}
		return runnerGoldenCapacity(c.t), nil, nil
	case slices.Contains(argv, "get") && slices.Contains(argv, "pods") && slices.ContainsFunc(argv, func(arg string) bool { return strings.HasPrefix(arg, "job-name=") }):
		c.runnerReads++
		if c.runnerExitErr {
			return nil, []byte("Error from server (NotFound): pods not found\n"), errors.New("exit status 1")
		}
		return []byte(c.runnerExit), nil, nil
	case slices.Contains(argv, "get"):
		c.statusReads++
		if c.statusErr || c.statusReads <= c.flakyStatus {
			return nil, []byte("Error from server (NotFound): jobs.batch not found\n"), errors.New("exit status 1")
		}
		if c.statusReads <= c.goingReads {
			return nil, nil, nil
		}
		return []byte(c.status), nil, nil
	case slices.Contains(argv, "rev-parse"):
		if c.failRevParse {
			return nil, nil, errors.New("exit status 1")
		}
	case slices.Contains(argv, "create"):
		if c.failSyncCreate {
			return nil, []byte("Error from server (AlreadyExists): pods \"gt-sweep-sync-gastown\" already exists\n"), errors.New("exit status 1")
		}
	case slices.Contains(argv, "apply"):
		c.applies++
		if c.applies == c.failApply {
			return nil, []byte("error: the server refused the document\n"), errors.New("exit status 1")
		}
	case slices.Contains(argv, "wait"):
		if c.failWait && !slices.ContainsFunc(argv, func(arg string) bool { return strings.HasPrefix(arg, "pod/gt-sweep-sync-") }) {
			return nil, []byte("error: timed out waiting for the condition\n"), errors.New("exit status 1")
		}
	case slices.Contains(argv, "exec"):
		// The sync stage's exec runs before the loop and must succeed: failProgress
		// fails only the exec into the Job, which is the Progress step.
		progress := slices.ContainsFunc(argv, func(arg string) bool { return strings.HasPrefix(arg, "job/") })
		if progress {
			c.progressReads++
		}
		if progress && (c.failProgress || c.progressReads <= c.failProgressN) {
			// The step prints a whole record and still fails: it must not be stored.
			stderr := c.progressStderr
			if stderr == nil {
				stderr = []byte("error: unable to exec into the run's Job\n")
			}
			return c.progress, stderr, errors.New("exit status 1")
		}
		return c.progress, nil, nil
	case slices.Contains(argv, "cp"):
		// The sync stage's copy lands in the repo claim; the reader's copies
		// bring the result and the per-unit logs home.
		if strings.HasSuffix(argv[len(argv)-1], sweeprunner.RepoMount) {
			if c.failSyncCopy {
				return nil, []byte("error: unable to copy into the sync pod\n"), errors.New("exit status 1")
			}
			return nil, nil, nil
		}
		logsSrc := ":" + sweeprunner.OutputDir + "/" + sweeprunner.LogsDirName
		if slices.ContainsFunc(argv, func(arg string) bool { return strings.HasSuffix(arg, logsSrc) }) {
			if c.noLogs {
				return nil, []byte("error: tar: /out/logs: Cannot stat: No such file or directory\n"), errors.New("exit status 1")
			}
			return nil, nil, nil
		}
		if c.failCopy {
			return nil, []byte("error: unable to copy from the pod\n"), errors.New("exit status 1")
		}
		if c.result == nil {
			return nil, []byte("error: cannot stat the result in the claim\n"), errors.New("exit status 1")
		}
		if !c.skipWrite {
			if err := sweeprunner.Write(filepath.Dir(argv[len(argv)-1]), *c.result); err != nil {
				c.t.Errorf("the fake copy writing the result: %v", err)
			}
		}
	}
	return nil, nil, nil
}

// TestRunnerClusterAnswersThePodRead drives the poll's pod read and Job status read directly.
func TestRunnerClusterAnswersThePodRead(t *testing.T) {
	t.Parallel()
	pod := []string{"get", "pods", "-l", "job-name=gt-sweep-x", "-o", "jsonpath={.items[0].status.containerStatuses[0].state.terminated.exitCode}"}
	job := []string{"get", "job", "gt-sweep-x", "-o", "jsonpath={.status.conditions[0].type}"}
	cases := []struct {
		name, exit             string
		pods, exitErr, wantErr bool
		runner, status         int
	}{
		{name: "the run pod read answers the exit code", pods: true, exit: "0", runner: 1},
		{name: "a run pod that is gone fails the read", pods: true, exitErr: true, wantErr: true, runner: 1},
		{name: "the Job status read is still a status read", status: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			argv := job
			if tc.pods {
				argv = pod
			}
			cluster := &runnerCluster{t: t, runnerExit: tc.exit, runnerExitErr: tc.exitErr}
			out, stderr, err := cluster.answer(argv)
			if (err != nil) != tc.wantErr || string(out) != tc.exit || cluster.runnerReads != tc.runner || cluster.statusReads != tc.status {
				t.Fatalf("argv = %q: stdout %q, stderr %q, err %v, runnerReads %d, statusReads %d; want %q, err %v, runner %d, status %d", argv, out, stderr, err, cluster.runnerReads, cluster.statusReads, tc.exit, tc.wantErr, tc.runner, tc.status)
			}
			if tc.wantErr && !strings.Contains(string(stderr), "NotFound") {
				t.Errorf("stderr = %q, want it to name NotFound", stderr)
			}
		})
	}
}

// runnerCalls returns the indexes of the commands whose argv holds every word.
func runnerCalls(ran []string, words ...string) []int {
	var at []int
	for i, cmd := range ran {
		fields := strings.Fields(cmd)
		all := true
		for _, w := range words {
			if !slices.Contains(fields, w) {
				all = false
				break
			}
		}
		if all {
			at = append(at, i)
		}
	}
	return at
}

// A Kubernetes run is launched as its plan renders it: the sync stage fills the
// repo claim, the output claim is applied before the Job, both as the rendered
// documents, and the stage folds the verdicts of the result the copy brought
// back (gt-2j3t7).
func TestTierSweepRunnerKubernetesLaunchesJob(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, spec, st := runnerKubernetesDaemon(t, now)
	result := runnerTestResult(spec, now)
	cmds := &runnerFakeCmds{answer: (&runnerCluster{t: t, status: "Complete", result: &result}).answer}
	d.execCmd = cmds.run

	stage := d.tierSweepRunRunner(context.Background(), st, spec)

	plan, err := sweeprunner.Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the spec: %v", err)
	}
	// The output claim's document, wherever in the plan it is applied.
	var outClaim []byte
	for _, step := range plan.Apply {
		var claim sweeprunner.Claim
		if json.Unmarshal(step.Stdin, &claim) == nil && claim.Metadata.Name == sweeprunner.OutClaimName(spec) {
			outClaim = step.Stdin
		}
	}
	if outClaim == nil {
		t.Fatalf("the rendered plan applies no output claim %q", sweeprunner.OutClaimName(spec))
	}
	claimAt, jobAt, syncAt := -1, -1, -1
	for i := range cmds.ran {
		switch {
		case claimAt < 0 && bytes.Equal(cmds.stdin[i], outClaim):
			claimAt = i
		case jobAt < 0 && bytes.Equal(cmds.stdin[i], plan.Job.JSON()):
			jobAt = i
		case syncAt < 0 && bytes.Equal(cmds.stdin[i], syncCreate(plan).Stdin):
			syncAt = i
		}
	}
	if claimAt < 0 {
		t.Fatalf("the output claim was never applied as its rendered document; commands: %q", cmds.ran)
	}
	if jobAt < 0 {
		t.Fatalf("the Job was never applied as its rendered document; commands: %q", cmds.ran)
	}
	if jobAt < claimAt {
		t.Errorf("the Job was applied at command %d, before its claim at %d: it would have nothing to write its result to", jobAt, claimAt)
	}
	if syncAt < 0 || syncAt > claimAt {
		t.Errorf("the sync pod was applied at command %d, want it before the output claim at %d: the Job would read a claim the sync stage never filled", syncAt, claimAt)
	}
	if stage.reason != "" {
		t.Fatalf("stage = %+v, want the copied result folded, not RED", stage)
	}
	for _, want := range []string{"integration GREEN passed=66", "race RED"} {
		if !strings.Contains(stage.output, want) {
			t.Errorf("stage output does not carry the copied verdict %q:\n%s", want, stage.output)
		}
	}
	if stage.exitCode != tierSweepRedExit {
		t.Errorf("exit code = %d, want the sweep's RED exit: the race tier the copied result names is RED", stage.exitCode)
	}
}

// TestRenderPlanSyncStepFailureIsRed drives the sync stage's copy through a
// fake kubectl that fails it: the launch stops at the failing step, so the Job
// is never applied, and the stage is RED carrying the step's stderr.
func TestRenderPlanSyncStepFailureIsRed(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, spec, st := runnerKubernetesDaemon(t, now)
	result := runnerTestResult(spec, now)
	cluster := &runnerCluster{t: t, status: "Complete", result: &result, failSyncCopy: true}
	cmds := &runnerFakeCmds{answer: cluster.answer}
	d.execCmd = cmds.run
	// The failed copy is retried after a 5s pause on the daemon's fake clock.
	// runOnClock advances that clock each time the retry blocks on it, so both
	// attempts run without the test replacing the clock.
	clk, ok := d.clock.(*clockwork.FakeClock)
	if !ok {
		t.Fatalf("test clock = %T, want a fake clock to advance", d.clock)
	}
	before := clk.Now()
	var stage tierSweepStageResult
	runOnClock(t, clk, 5*time.Second, func() {
		stage = d.tierSweepRunRunner(context.Background(), st, spec)
	})

	if stage.reason != tierSweepRunnerNoResult {
		t.Fatalf("stage = %+v, want RED with reason %q", stage, tierSweepRunnerNoResult)
	}
	if stage.exitCode == 0 {
		t.Error("exit code 0 for a run whose sync stage never filled the repo claim")
	}
	if n := strings.Count(stage.output, "unable to copy into the sync pod"); n != 2 {
		t.Errorf("stage output carries the failed copy's stderr %d times, want once per attempt:\n%s", n, stage.output)
	}
	if waited := clk.Now().Sub(before); waited < 5*time.Second {
		t.Errorf("the daemon clock moved %v, want the copy's retry to pause 5s on it", waited)
	}
	plan, err := sweeprunner.Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the spec: %v", err)
	}
	for i := range cmds.ran {
		if bytes.Equal(cmds.stdin[i], plan.Job.JSON()) {
			t.Errorf("the Job was applied at command %q after the sync copy failed", cmds.ran[i])
		}
	}
}

// TestRenderPlanOwnClaimRemovalFailureStopsTheLaunch fails the launch's removal of a
// claim of its own run id: it stops there, applies neither document, and names the claim (gt-595q5q).
func TestRenderPlanOwnClaimRemovalFailureStopsTheLaunch(t *testing.T) {
	t.Parallel()
	d, spec, st := runnerKubernetesDaemon(t, atHour(time.Now(), 15))
	claim := sweeprunner.OutClaimName(spec)
	cmds := &runnerFakeCmds{answer: func(argv []string) ([]byte, []byte, error) {
		if slices.Contains(argv, "delete") && slices.Contains(argv, claim) {
			return nil, []byte("error: the claim is still mounted by a pod\n"), errors.New("exit status 1")
		}
		return (&runnerCluster{t: t}).answer(argv)
	}}
	d.execCmd = cmds.run
	if stage := d.tierSweepRunRunner(context.Background(), st, spec); stage.reason != tierSweepRunnerNoResult || stage.exitCode == 0 || !strings.Contains(stage.output, claim) {
		t.Fatalf("stage = %+v, want RED naming the claim %q", stage, claim)
	}
	at := runnerCalls(cmds.ran, "delete", "persistentvolumeclaim", claim)
	if len(at) == 0 {
		t.Fatalf("the launch never removed the claim %q: %q", claim, cmds.ran)
	}
	for _, argv := range cmds.ran[at[0]:] {
		if slices.Contains(strings.Fields(argv), "apply") {
			t.Errorf("command %q applied after the claim's removal failed", argv)
		}
	}
}

// TestSweepMirrorWithNoRefsFailsBeforeTheFetch drives a mirror a killed clone left
// behind (HEAD resolves to nothing): the HEAD check fails, the stage is RED naming
// that step, and neither the fetch nor anything after it runs, so no full fetch
// reaches an empty repository (gt-4dx0su).
func TestSweepMirrorWithNoRefsFailsBeforeTheFetch(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, spec, st := runnerKubernetesDaemon(t, now)
	result := runnerTestResult(spec, now)
	cluster := &runnerCluster{t: t, status: "Complete", result: &result, failRevParse: true}
	cmds := &runnerFakeCmds{answer: cluster.answer}
	d.execCmd = cmds.run

	stage := d.tierSweepRunRunner(context.Background(), st, spec)

	if stage.reason != tierSweepRunnerNoResult || stage.exitCode == 0 {
		t.Fatalf("stage = %+v, want RED with reason %q", stage, tierSweepRunnerNoResult)
	}
	if !strings.Contains(stage.output, "rev-parse --verify --quiet HEAD failed") {
		t.Errorf("stage output does not name the HEAD check:\n%s", stage.output)
	}
	if n := len(runnerCalls(cmds.ran, "fetch")) + len(runnerCalls(cmds.ran, "create")); n != 0 {
		t.Errorf("%d fetch or create commands ran after the failed check: %q", n, cmds.ran)
	}
}

// syncCreate is the plan's step that creates the sync pod, found by what it runs
// and not by its place in the plan, which every new first step moves.
func syncCreate(plan sweeprunner.Plan) sweeprunner.Step {
	for _, step := range plan.Apply {
		if slices.Contains(step.Argv, "create") {
			return step
		}
	}
	return sweeprunner.Step{}
}

// mirrorFSRecorder is the mirror's filesystem, in memory: the paths that exist, and
// every operation in order.
type mirrorFSRecorder struct {
	paths map[string]bool
	ops   []string
	// fail makes the named operation (lstat, removeAll, mkdirAll, create, remove) fail.
	fail map[string]error
	// lstatFail makes the lstat of one path fail, the marker's and not an ancestor's.
	lstatFail map[string]error
}

// regularInfo is the FileInfo of a recorded path: a regular file.
type regularInfo struct{ fs.FileInfo }

func (regularInfo) Mode() fs.FileMode { return 0o600 }

func (m *mirrorFSRecorder) fs() *tierSweepMirrorFS {
	return &tierSweepMirrorFS{
		// The recorder models no directories: an ancestor is missing, so the
		// preparation creates it; a recorded path is a regular file (the marker,
		// or the half-written mirror, whose type nothing here reads).
		lstat: func(p string) (fs.FileInfo, error) {
			if err := cmp.Or(m.lstatFail[p], m.fail["lstat"]); err != nil {
				return nil, err
			}
			if m.paths[p] {
				return regularInfo{}, nil
			}
			return nil, fs.ErrNotExist
		},
		removeAll: func(p string) error {
			m.ops = append(m.ops, "removeAll "+p)
			delete(m.paths, p)
			return m.fail["removeAll"]
		},
		mkdirAll: func(p string) error { return m.fail["mkdirAll"] },
		create:   func(p string) error { m.ops = append(m.ops, "create "+p); m.paths[p] = true; return m.fail["create"] },
		remove:   func(p string) error { m.ops = append(m.ops, "remove "+p); delete(m.paths, p); return m.fail["remove"] },
	}
}

// TestTierSweepMirrorRebuildsAfterAnInterruptedUpdate holds the rule: the updating
// marker is written before the plan's steps, a launch that finds it removes exactly
// the built mirror path and the marker before the steps (so the clone rebuilds it),
// a launch that succeeds removes the marker and keeps the mirror, one that fails
// leaves the marker, and a rig name that is not one path segment is refused before
// any removal (gt-kx3plk).
func TestTierSweepMirrorRebuildsAfterAnInterruptedUpdate(t *testing.T) {
	t.Parallel()
	// run builds one daemon whose mirror is the rig's built path and launches twice
	// on it, the cluster failing the HEAD check only when fail says so.
	run := func(t *testing.T, rec *mirrorFSRecorder, fails ...bool) (errs []error, mirror string) {
		t.Helper()
		d, spec, st := runnerKubernetesDaemon(t, atHour(time.Now(), 15))
		d.tierSweepSeams.mirrorFS = rec.fs()
		mirror = filepath.Join(d.config.TownRoot, ".runtime", "sweep-repo", "gastown.git")
		spec.Snapshot = mirror
		for _, fail := range fails {
			cluster := &runnerCluster{t: t, status: "Complete", failRevParse: fail}
			d.execCmd = (&runnerFakeCmds{answer: cluster.answer}).run
			errs = append(errs, d.tierSweepLaunchRunner(context.Background(), st, spec).err)
		}
		return errs, mirror
	}
	t.Run("a marker left by a killed update removes the mirror and the marker, then the steps run", func(t *testing.T) {
		t.Parallel()
		rec := &mirrorFSRecorder{paths: map[string]bool{}}
		// The same town for the fixture and the pre-seeded marker: seed after the path is known.
		d, spec, st := runnerKubernetesDaemon(t, atHour(time.Now(), 15))
		mirror := filepath.Join(d.config.TownRoot, ".runtime", "sweep-repo", "gastown.git")
		spec.Snapshot = mirror
		rec.paths[mirror], rec.paths[mirror+".updating"] = true, true // a half-written clone: the directory and the marker
		d.tierSweepSeams.mirrorFS = rec.fs()
		cmds := &runnerFakeCmds{answer: (&runnerCluster{t: t, status: "Complete"}).answer}
		d.execCmd = cmds.run
		got := d.tierSweepLaunchRunner(context.Background(), st, spec)
		if got.err != nil {
			t.Fatalf("the launch failed: %v", got.err)
		}
		want := []string{"removeAll " + mirror, "remove " + mirror + ".updating", "create " + mirror + ".updating", "remove " + mirror + ".updating"}
		if !slices.Equal(rec.ops, want) {
			t.Errorf("filesystem operations %q, want %q: exactly the built path removed, the marker written before the steps and removed after them", rec.ops, want)
		}
		if len(runnerCalls(cmds.ran, "clone")) != 1 {
			t.Errorf("the plan's clone did not run once after the removal: %q", cmds.ran)
		}
	})
	t.Run("a launch that succeeds keeps the mirror and removes only its own marker", func(t *testing.T) {
		t.Parallel()
		rec := &mirrorFSRecorder{paths: map[string]bool{}}
		errs, mirror := run(t, rec, false)
		want := []string{"create " + mirror + ".updating", "remove " + mirror + ".updating"}
		if errs[0] != nil || !slices.Equal(rec.ops, want) {
			t.Errorf("err %v, filesystem operations %q, want %q", errs[0], rec.ops, want)
		}
	})
	t.Run("a launch that fails leaves the marker, and the next one rebuilds", func(t *testing.T) {
		t.Parallel()
		rec := &mirrorFSRecorder{paths: map[string]bool{}}
		errs, mirror := run(t, rec, true, false)
		if errs[0] == nil {
			t.Fatal("a failed HEAD check did not fail the launch")
		}
		want := []string{"create " + mirror + ".updating", "removeAll " + mirror, "remove " + mirror + ".updating", "create " + mirror + ".updating", "remove " + mirror + ".updating"}
		if errs[1] != nil || !slices.Equal(rec.ops, want) {
			t.Errorf("second launch err %v, operations %q, want %q: the failed one's marker stays and the next removes the mirror, then updates", errs[1], rec.ops, want)
		}
	})
	t.Run("an active sweep Job refuses the launch before anything is removed", func(t *testing.T) {
		t.Parallel()
		rec := &mirrorFSRecorder{paths: map[string]bool{}}
		d, spec, st := runnerKubernetesDaemon(t, atHour(time.Now(), 15))
		d.tierSweepSeams.mirrorFS = rec.fs()
		mirror := filepath.Join(d.config.TownRoot, ".runtime", "sweep-repo", "gastown.git")
		spec.Snapshot = mirror
		rec.paths[mirror], rec.paths[mirror+".updating"] = true, true // a marker, and a Job still reading the mirror
		cluster := &runnerCluster{t: t, jobs: "gt-sweep-gastown-deadbeef-otherrun\n", status: "Complete"}
		d.execCmd = (&runnerFakeCmds{answer: cluster.answer}).run
		var busy *sweeprunner.ActiveJob
		if got := d.tierSweepLaunchRunner(context.Background(), st, spec); !errors.As(got.err, &busy) || len(rec.ops) != 0 {
			t.Errorf("err %v, operations %q, want the launch refused for the running Job with nothing removed", got.err, rec.ops)
		}
	})
	t.Run("a marker that cannot be removed after a good run fails the launch loud", func(t *testing.T) {
		t.Parallel()
		rec := &mirrorFSRecorder{paths: map[string]bool{}, fail: map[string]error{"remove": errors.New("denied")}}
		errs, _ := run(t, rec, false)
		if errs[0] == nil || !strings.Contains(errs[0].Error(), "could not be removed") {
			t.Errorf("err %v, want the launch failed naming the marker", errs[0])
		}
	})
	for _, rig := range []string{"a/b", "..", ".", "", "x\\y"} {
		t.Run("the rig name "+rig+" is refused before any removal", func(t *testing.T) {
			t.Parallel()
			rec := &mirrorFSRecorder{paths: map[string]bool{}}
			d, spec, _ := runnerKubernetesDaemon(t, atHour(time.Now(), 15))
			d.tierSweepSeams.mirrorFS = rec.fs()
			spec.Rig = rig
			spec.Snapshot = filepath.Join(d.config.TownRoot, ".runtime", "sweep-repo", rig+".git")
			rec.paths[spec.Snapshot+".updating"] = true // a marker that would otherwise remove the path
			if marker, err := d.tierSweepMirrorPrepare(spec); err == nil || marker != "" || len(rec.ops) != 0 {
				t.Errorf("rig %q: marker %q, err %v, operations %q: want the preparation refused with nothing removed", rig, marker, err, rec.ops)
			}
		})
	}
	t.Run("a Snapshot that is not the built path is refused with nothing removed", func(t *testing.T) {
		t.Parallel()
		rec := &mirrorFSRecorder{paths: map[string]bool{}}
		d, spec, _ := runnerKubernetesDaemon(t, atHour(time.Now(), 15))
		d.tierSweepSeams.mirrorFS = rec.fs()
		spec.Snapshot = "/elsewhere/gastown.git"
		rec.paths[spec.Snapshot+".updating"] = true
		if _, err := d.tierSweepMirrorPrepare(spec); err == nil || len(rec.ops) != 0 {
			t.Errorf("err %v, operations %q, want the foreign path refused", err, rec.ops)
		}
	})
}

// TestTierSweepMirrorPreparationFailuresAreLoud holds that every filesystem failure of
// the marker and the rebuild fails the launch with the operation's own error and the
// path it was about, never a silent skip (gt-kx3plk).
func TestTierSweepMirrorPreparationFailuresAreLoud(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		op      string
		marker  bool // the marker is already there, so the rebuild runs
		wantErr string
	}{
		{"lstat", false, "reading"},
		{"removeAll", true, "removing the unfinished mirror"},
		{"remove", true, "removing the marker"},
		{"mkdirAll", false, "creating"},
		{"create", false, "writing the marker"},
	} {
		t.Run(tc.op, func(t *testing.T) {
			t.Parallel()
			rec := &mirrorFSRecorder{paths: map[string]bool{}, fail: map[string]error{tc.op: errors.New("denied")}}
			d, spec, _ := runnerKubernetesDaemon(t, atHour(time.Now(), 15))
			d.tierSweepSeams.mirrorFS = rec.fs()
			spec.Snapshot = filepath.Join(d.config.TownRoot, ".runtime", "sweep-repo", "gastown.git")
			rec.paths[spec.Snapshot+".updating"] = tc.marker
			if _, err := d.tierSweepMirrorPrepare(spec); err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "denied") || (tc.op == "mkdirAll" && !strings.Contains(err.Error(), "sweep-repo")) {
				t.Errorf("%s failing: err %v, want it naming %q and the cause", tc.op, err, tc.wantErr)
			}
		})
	}
}

// TestTierSweepMirrorLaunchesAreSequential pins the ordering the shared mirror needs:
// a launch returns only after its copy out of the mirror has run, and the marker is
// removed before the next launch writes its own, so no fetch runs while a copy of
// the previous launch is still reading (gt-kx3plk).
func TestTierSweepMirrorLaunchesAreSequential(t *testing.T) {
	t.Parallel()
	d, spec, st := runnerKubernetesDaemon(t, atHour(time.Now(), 15))
	rec := &mirrorFSRecorder{paths: map[string]bool{}}
	d.tierSweepSeams.mirrorFS = rec.fs()
	mirror := filepath.Join(d.config.TownRoot, ".runtime", "sweep-repo", "gastown.git")
	spec.Snapshot = mirror
	cmds := &runnerFakeCmds{answer: (&runnerCluster{t: t, status: "Complete"}).answer}
	d.execCmd = cmds.run
	firstEnd := 0
	for i := 0; i < 2; i++ {
		if got := d.tierSweepLaunchRunner(context.Background(), st, spec); got.err != nil {
			t.Fatalf("launch %d failed: %v", i+1, got.err)
		}
		if i == 0 {
			firstEnd = len(cmds.ran)
		}
	}
	plan, err := sweeprunner.Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the spec: %v", err)
	}
	var copyArgv, fetchArgv string
	for _, step := range plan.Apply {
		joined := strings.Join(step.Argv, " ")
		if slices.Contains(step.Argv, "cp") {
			copyArgv = joined
		}
		if slices.Contains(step.Argv, "fetch") {
			fetchArgv = joined
		}
	}
	// The fake records the exact argv of each command; launch one's commands end at
	// firstEnd, so a copy found before it is launch one's and a fetch found after it
	// is launch two's.
	cp, fetch1 := slices.Index(cmds.ran[:firstEnd], copyArgv), slices.Index(cmds.ran[:firstEnd], fetchArgv)
	fetch2 := slices.Index(cmds.ran[firstEnd:], fetchArgv)
	if copyArgv == "" || fetchArgv == "" || fetch1 < 0 || cp < fetch1 || fetch2 < 0 {
		t.Errorf("copy %d and first fetch %d in launch one (of %d commands), second fetch %d in launch two: want launch one's fetch, then its copy, then launch two's fetch", cp, fetch1, firstEnd, fetch2)
	}
	want := []string{"create " + mirror + ".updating", "remove " + mirror + ".updating", "create " + mirror + ".updating", "remove " + mirror + ".updating"}
	if !slices.Equal(rec.ops, want) {
		t.Errorf("marker operations %q, want %q: each launch's marker is gone before the next is written", rec.ops, want)
	}
}

// TestSweepMirrorStepsLogTheirSeconds holds the log line the delta-fetch reading
// depends on: the mirror's clone and its fetch each log the rig and the seconds
// the command took, and no other command does (gt-4dx0su).
func TestSweepMirrorStepsLogTheirSeconds(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, _, _, logs := newTierSweepDaemon(t, now, "gastown")
	clk, ok := d.clock.(*clockwork.FakeClock)
	if !ok {
		t.Fatalf("the daemon's clock is %T, want the fake", d.clock)
	}
	d.execCmd = func(cmd *exec.Cmd) ([]byte, []byte, error) {
		switch {
		case slices.Contains(cmd.Args, "clone"):
			clk.Advance(8 * time.Second)
		case slices.Contains(cmd.Args, "fetch"):
			clk.Advance(2 * time.Second)
			return nil, []byte("fatal: boom\n"), errors.New("exit status 128")
		}
		return nil, nil, nil
	}
	mirror := "/town/.runtime/sweep-repo/gastown.git"
	steps := []sweeprunner.Step{
		{Argv: []string{"git", "clone", "--mirror", "--quiet", "/town/gastown/.repo.git", mirror}},
		{Argv: []string{"git", "--git-dir", mirror, "rev-parse", "--verify", "--quiet", "HEAD"}},
		{Argv: []string{"git", "--git-dir", mirror, "fetch", "--quiet", "--prune", "/town/gastown/.repo.git", "+refs/*:refs/*"}},
	}
	if _, code := tierSweepRunSteps(context.Background(), d, steps); code == 0 {
		t.Fatal("the failing fetch ended the run with exit 0")
	}
	got := logs.String()
	for _, want := range []string{"tier_sweep: gastown: mirror clone took 8s (ok)", "tier_sweep: gastown: mirror fetch took 2s (failed)"} {
		if !strings.Contains(got, want) {
			t.Errorf("the log lacks %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "mirror ") != 2 {
		t.Errorf("the HEAD check logged a line too, want one line each for the clone and the fetch:\n%s", got)
	}
}

// TestTierSweepMirrorCloneOfAnExistingMirrorLogsSkipped holds the clone's log
// line to the outcome the clone step decided: the marker the step skips on logs
// a skip, another clone failure still logs failed, and a clone that ran logs ok
// (gt-te7hd1).
func TestTierSweepMirrorCloneOfAnExistingMirrorLogsSkipped(t *testing.T) {
	t.Parallel()
	mirror := "/town/.runtime/sweep-repo/gastown.git"
	clone := sweeprunner.Step{
		Argv:     []string{"git", "clone", "--mirror", "--quiet", "/town/gastown/.repo.git", mirror},
		SkipWhen: sweeprunner.MirrorCloneSkipText,
	}
	existing := "fatal: destination path '" + mirror + "' " + sweeprunner.MirrorCloneSkipText + "\n"
	for _, tc := range []struct {
		name   string
		stderr string
		err    error
		want   string
	}{
		{"the marker is a skip", existing, errors.New("exit status 128"), "tier_sweep: gastown: mirror clone took 0s (skipped: the mirror exists)"},
		{"another clone failure is failed", "fatal: unable to access '/town/gastown/.repo.git'\n", errors.New("exit status 128"), "tier_sweep: gastown: mirror clone took 0s (failed)"},
		{"a clone that ran is ok", "", nil, "tier_sweep: gastown: mirror clone took 0s (ok)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, _, logs := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
			d.execCmd = func(*exec.Cmd) ([]byte, []byte, error) {
				return nil, []byte(tc.stderr), tc.err
			}
			tierSweepRunSteps(context.Background(), d, []sweeprunner.Step{clone})
			if got := logs.String(); !strings.Contains(got, tc.want) {
				t.Errorf("the log lacks %q:\n%s", tc.want, got)
			}
		})
	}
}

// TestSyncPodIsCreatedAtomicallyAndTeardownCountIsExact drives a sync whose pod
// already exists: the create fails AlreadyExists, so the stage is RED carrying
// that stderr, no Job is applied, and the teardown's exact four removals run.
func TestSyncPodIsCreatedAtomicallyAndTeardownCountIsExact(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, spec, st := runnerKubernetesDaemon(t, now)
	result := runnerTestResult(spec, now)
	cluster := &runnerCluster{t: t, status: "Complete", result: &result, failSyncCreate: true}
	cmds := &runnerFakeCmds{answer: cluster.answer}
	d.execCmd = cmds.run

	stage := d.tierSweepRunRunner(context.Background(), st, spec)

	if stage.reason != tierSweepRunnerNoResult {
		t.Fatalf("stage = %+v, want RED with reason %q: a sync that never filled the claim has no run", stage, tierSweepRunnerNoResult)
	}
	if stage.exitCode == 0 {
		t.Error("exit code 0 for a run whose sync pod already existed")
	}
	if !strings.Contains(stage.output, "AlreadyExists") {
		t.Errorf("stage output does not carry the create's stderr:\n%s", stage.output)
	}
	if n := len(runnerCalls(cmds.ran, "create")); n != 1 {
		t.Errorf("creates = %d, want the one atomic create of the sync pod: %q", n, cmds.ran)
	}
	plan, err := sweeprunner.Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the spec: %v", err)
	}
	for i := range cmds.ran {
		if bytes.Equal(cmds.stdin[i], plan.Job.JSON()) {
			t.Errorf("the Job was applied at command %q after the sync pod's create failed", cmds.ran[i])
		}
	}
	if n := len(runnerCalls(cmds.ran, "delete")); n != 4 {
		t.Errorf("removals = %d, want the teardown's exact four and no sync stage removal: %q", n, cmds.ran)
	}
}

// TestTierSweepRunnerGuardsRefuseAMalformedGuard holds the guard loop to deny:
// a guard with no command, or one with no refusal to apply to its listing, is
// not a check that passed.
func TestTierSweepRunnerGuardsRefuseAMalformedGuard(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		guard sweeprunner.Guard
		want  string
	}{
		{
			name:  "a guard with no command",
			guard: sweeprunner.Guard{Refuse: func([]byte) error { return nil }},
			want:  "no command",
		},
		{
			name:  "a guard with no refusal",
			guard: sweeprunner.Guard{Step: sweeprunner.Step{Argv: []string{"kubectl", "get", "jobs"}}},
			want:  "no refusal",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{}
			out, code, err := d.tierSweepRunnerGuards(context.Background(), []sweeprunner.Guard{tc.guard})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("guards error = %v, want one naming %q", err, tc.want)
			}
			if code == 0 {
				t.Errorf("exit code = %d for a guard the daemon cannot run, want a refusal", code)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("output does not carry %q:\n%s", tc.want, out)
			}
		})
	}
}

// TestSyncRefusesWhileASweepJobReadsTheClaim drives the guard through a fake
// kubectl: a rig sweep Job still active defers the run, naming it, with no RED
// verdict and nothing applied; a listing that cannot be read defers the run
// too, since a read that did not answer is no verdict on the sweep Job
// (gt-gg9hv.56). A Job whose listing holds three true condition types ending in
// Complete is ended, not refused, so the run goes on in its order.
func TestSyncRefusesWhileASweepJobReadsTheClaim(t *testing.T) {
	t.Parallel()
	const activeJob = "gt-sweep-gastown-deadbeef-otherrun"
	for _, tc := range []struct {
		name string
		jobs string
		err  bool
		want string
	}{
		{name: "an unlabelled active Job", jobs: activeJob + "\n", want: activeJob},
		{name: "a true condition neither ended type", jobs: activeJob + " Suspended\n", want: activeJob},
		{name: "a listing that cannot be read", err: true, want: "the guard's read failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := atHour(time.Now(), 15)
			d, spec, st := runnerKubernetesDaemon(t, now)
			result := runnerTestResult(spec, now)
			cluster := &runnerCluster{t: t, jobs: tc.jobs, jobsErr: tc.err, status: "Complete", result: &result}
			cmds := &runnerFakeCmds{answer: cluster.answer}
			d.execCmd = cmds.run

			stage := d.tierSweepRunRunner(context.Background(), st, spec)

			if tc.err {
				var unreadable *sweeprunner.GuardUnreadable
				if stage.ran || !errors.As(stage.err, &unreadable) {
					t.Fatalf("stage = %+v, want the run deferred on the guard's unreadable listing", stage)
				}
				if !strings.Contains(unreadable.Line(), tc.want) {
					t.Errorf("deferral line %q does not say %q", unreadable.Line(), tc.want)
				}
			} else {
				var busy *sweeprunner.ActiveJob
				if stage.ran || !errors.As(stage.err, &busy) || busy.Name != tc.want {
					t.Fatalf("stage = %+v, want the run deferred on the running Job %q", stage, tc.want)
				}
				if stage.reason != "" || strings.Contains(stage.output, tierSweepRunnerNoResult) {
					t.Errorf("stage = %+v, want no RED verdict and no %q reason", stage, tierSweepRunnerNoResult)
				}
			}
			for _, argv := range cmds.ran {
				if slices.Contains(strings.Fields(argv), "apply") || slices.Contains(strings.Fields(argv), "create") {
					t.Errorf("a step applied %q after the guard refused; nothing must be applied", argv)
				}
			}
			if len(cmds.ran) == 0 || !slices.Contains(strings.Fields(cmds.ran[0]), "jobs") {
				t.Errorf("commands = %q, want the first to be the guard's listing of the Jobs", cmds.ran)
			}
			if len(cmds.ran) > 0 && slices.Contains(strings.Fields(cmds.ran[0]), "-l") {
				t.Errorf("the guard runs %q, want an unlabelled listing: a Job that lost its labels still reads the claim", cmds.ran[0])
			}
		})
	}

	t.Run("three condition types ending in Complete", func(t *testing.T) {
		t.Parallel()
		now := atHour(time.Now(), 15)
		d, spec, st := runnerKubernetesDaemon(t, now)
		result := runnerTestResult(spec, now)
		cluster := &runnerCluster{
			t:      t,
			jobs:   "gt-sweep-gastown-deadbeef-donerun SuccessCriteriaMet Complete FailureTarget\n",
			status: "Complete",
			result: &result,
		}
		cmds := &runnerFakeCmds{answer: cluster.answer}
		d.execCmd = cmds.run

		stage := d.tierSweepRunRunner(context.Background(), st, spec)

		if stage.reason != "" {
			t.Fatalf("stage = %+v, want the ended Job to pass the guard and the copied result folded", stage)
		}
		if len(runnerCalls(cmds.ran, "create")) == 0 {
			t.Errorf("commands = %q, want the sync pod created after the guard passed", cmds.ran)
		}
	})
}

// A run's objects come down only after its result is read, whichever way the
// Job ended: the copy runs first, then the teardown removes the sync pod, the
// Job, the reader pod and the output claim. The repo claim every run reuses is
// never removed (gt-2j3t7).
func TestTierSweepRunnerKubernetesTeardown(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"Complete", "Failed"} {
		t.Run("the Job ended "+status, func(t *testing.T) {
			t.Parallel()
			now := atHour(time.Now(), 15)
			d, spec, st := runnerKubernetesDaemon(t, now)
			result := runnerTestResult(spec, now)
			cmds := &runnerFakeCmds{answer: (&runnerCluster{t: t, status: status, result: &result}).answer}
			d.execCmd = cmds.run

			stage := d.tierSweepRunRunner(context.Background(), st, spec)

			if stage.reason != "" {
				t.Fatalf("stage = %+v, want the copied result folded", stage)
			}
			// The sync stage copies into the repo claim; then the result, its
			// logs and the cache trim record come home, the result first.
			copies := runnerCalls(cmds.ran, "cp")
			if len(copies) != 4 {
				t.Fatalf("copies = %d, want the sync copy, the result, the logs and the cache trim record: %q", len(copies), cmds.ran)
			}
			lastCopy := copies[len(copies)-1]
			deletes := runnerCalls(cmds.ran, "delete")
			// The sync stage removes its pod itself, the launch removes the rig's
			// stale output claims and a claim left under this run's own name, and
			// the teardown removes the sync pod again with --ignore-not-found
			// along with the rest.
			if len(deletes) != 7 {
				t.Fatalf("removals = %d, want the sync stage's, the stale claims', the run's own claim's and the teardown's four: %q", len(deletes), cmds.ran)
			}
			teardown := deletes[len(deletes)-4:]
			for i, word := range []string{"pod", "job", "pod", "persistentvolumeclaim"} {
				at := teardown[i]
				if !slices.Contains(strings.Fields(cmds.ran[at]), word) {
					t.Errorf("teardown removal %d is %q, want one that removes a %s", i, cmds.ran[at], word)
				}
				if at < lastCopy {
					t.Errorf("teardown removal %q ran before the result and its logs were copied out", cmds.ran[at])
				}
			}
			for _, at := range deletes {
				if strings.Contains(cmds.ran[at], sweeprunner.RepoClaimName(spec.Rig)) {
					t.Errorf("a removal runs %q, which removes the repo claim every run reuses", cmds.ran[at])
				}
			}
		})
	}
}

// A Kubernetes run whose result the daemon cannot bring home is RED with the
// no-result reason, and its objects still come down, so no run is left behind a
// verdict the daemon has already taken (gt-2j3t7).
func TestTierSweepRunnerKubernetesRedAndTornDown(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		status         string
		statusErr      bool
		noResult       bool
		skipWrite      bool
		failCopy       bool
		failWait       bool
		failSyncCreate bool
		failApply      int
		// wantDeletes is the teardown's four removals, plus the sync stage's
		// own removal, the stale output claims' and the run's own claim's when
		// the launch reached them.
		wantDeletes int
	}{
		{name: "the Job ended with no result", status: "Failed", noResult: true, wantDeletes: 7},
		{name: "the status cannot be read", statusErr: true, wantDeletes: 7},
		{name: "the copy succeeds and writes nothing", status: "Complete", skipWrite: true, wantDeletes: 7},
		{name: "the copy fails", status: "Complete", failCopy: true, wantDeletes: 7},
		{name: "the reader pod never becomes ready", status: "Complete", failWait: true, wantDeletes: 7},
		{name: "the repo claim cannot be applied", status: "Complete", failApply: 1, wantDeletes: 4},
		{name: "the sync pod already exists", status: "Complete", failSyncCreate: true, wantDeletes: 4},
		{name: "the output claim cannot be applied", status: "Complete", failApply: 2, wantDeletes: 7},
		{name: "the Job cannot be applied", status: "Complete", failApply: 3, wantDeletes: 7},
		{name: "the reader pod cannot be applied", status: "Complete", failApply: 4, wantDeletes: 7},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := atHour(time.Now(), 15)
			d, spec, st := runnerKubernetesDaemon(t, now)
			cluster := &runnerCluster{t: t, status: tc.status, statusErr: tc.statusErr, skipWrite: tc.skipWrite, failCopy: tc.failCopy, failWait: tc.failWait, failSyncCreate: tc.failSyncCreate, failApply: tc.failApply}
			if !tc.noResult {
				result := runnerTestResult(spec, now)
				cluster.result = &result
			}
			cmds := &runnerFakeCmds{answer: cluster.answer}
			d.execCmd = cmds.run

			stage := d.tierSweepRunRunner(context.Background(), st, spec)

			if stage.reason != tierSweepRunnerNoResult {
				t.Fatalf("stage = %+v, want RED with reason %q", stage, tierSweepRunnerNoResult)
			}
			if stage.exitCode == 0 {
				t.Error("exit code 0 for a run whose result was never read; the cycle would record a clean sweep")
			}
			if tc.statusErr && !strings.Contains(stage.output, "the run's status cannot be read") {
				t.Errorf("stage output does not name the status read that failed on the look that judged it:\n%s", stage.output)
			}
			// The teardown's four removals run whether or not the launch got as
			// far as its own sync-pod removal.
			if n := len(runnerCalls(cmds.ran, "delete")); n != tc.wantDeletes {
				t.Errorf("removals = %d, want %d, the teardown's four, the sync stage's own, the stale claims' and the run's own claim's when the launch reached them: %q", n, tc.wantDeletes, cmds.ran)
			}
		})
	}
}

// One failed status read is not a verdict: a run that is going well can fail a
// read, and the poll asks again on its next tick, so the run's result is still
// folded and the run is torn down after it is read (gt-2j3t7).
func TestTierSweepRunnerKubernetesStatusReadRetried(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, spec, st := runnerKubernetesDaemon(t, now)
	result := runnerTestResult(spec, now)
	cluster := &runnerCluster{t: t, status: "Complete", result: &result, flakyStatus: 1}
	cmds := &runnerFakeCmds{answer: cluster.answer}
	d.execCmd = cmds.run
	d.tierSweepSeams.pollInterval = time.Millisecond
	// The wait keeps polling past the failed read; only the next tick reads again.
	d.tierSweepSeams.budgetTimer = runnerBudgetNeverEnds

	stage := d.tierSweepRunRunner(context.Background(), st, spec)

	if stage.reason != "" {
		t.Fatalf("stage = %+v, want the copied result folded, not RED on the one failed read", stage)
	}
	if n := len(runnerCalls(cmds.ran, "get", "job")); n < 2 {
		t.Errorf("status reads = %d, want the poll to ask again after the failed one: %q", n, cmds.ran)
	}
	if !strings.Contains(stage.output, "integration GREEN passed=66") {
		t.Errorf("stage output does not carry the copied verdict:\n%s", stage.output)
	}
	if n := len(runnerCalls(cmds.ran, "delete")); n != 7 {
		t.Errorf("removals = %d, want the sync pod, the Job, the reader pod and the claim once the result was read, plus the sync stage's own removal, the stale claims' and the run's own claim's: %q", n, cmds.ran)
	}
}

// tierSweepRunnerCollect is the step the poll takes each time the result is not
// on the host yet. It copies only a run that has ended, reports a run still going
// as not yet, and refuses what it cannot read or copy (gt-2j3t7).
func TestTierSweepRunnerCollect(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name              string
		status            string
		statusErr         bool
		runnerExit        string
		runnerExitErr     bool
		noResult          bool
		backend           string
		noRunner          bool
		badSpec           bool
		wantCopied        bool
		wantErr           bool
		wantCopy          bool
		wantRunnerRead    int
		wantFailedReadLog bool
	}{
		{name: "a docker run writes its own result", backend: config.TierSweepRunnerDocker},
		{name: "a run still going is not copied", status: "", runnerExit: "", wantRunnerRead: 1},
		{name: "a run whose runner exited but whose Job still runs is copied", status: "", runnerExit: "0", wantCopied: true, wantCopy: true, wantRunnerRead: 1},
		{name: "a run whose runner exited with code 1 while its Job still runs is copied", status: "", runnerExit: "1", wantCopied: true, wantCopy: true, wantRunnerRead: 1},
		{name: "a run whose runner was killed with code 137 while its Job still runs is copied", status: "", runnerExit: "137", wantCopied: true, wantCopy: true, wantRunnerRead: 1},
		{name: "a pod read that fails leaves the run going", status: "", runnerExitErr: true, wantRunnerRead: 1, wantFailedReadLog: true},
		{name: "a run that completed is copied", status: "Complete", wantCopied: true, wantCopy: true},
		{name: "an ended Job is copied without reading the pod", status: "Complete", runnerExit: "0", wantCopied: true, wantCopy: true},
		{name: "a run that failed is copied", status: "Failed", wantCopied: true, wantCopy: true},
		{name: "a status that cannot be read is refused", statusErr: true, wantErr: true},
		{name: "a copy with no result in the claim is refused", status: "Failed", noResult: true, wantErr: true, wantCopy: true},
		{name: "a missing runner block is refused", noRunner: true, wantErr: true},
		{name: "a backend the daemon does not know is refused", backend: "podman", wantErr: true},
		{name: "a spec no backend renders is refused", badSpec: true, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := atHour(time.Now(), 15)
			d, spec, _ := runnerKubernetesDaemon(t, now)
			var logs bytes.Buffer
			d.logger = log.New(&logs, "", 0)
			cluster := &runnerCluster{t: t, status: tc.status, statusErr: tc.statusErr, runnerExit: tc.runnerExit, runnerExitErr: tc.runnerExitErr}
			if !tc.noResult {
				result := runnerTestResult(spec, now)
				cluster.result = &result
			}
			cmds := &runnerFakeCmds{answer: cluster.answer}
			d.execCmd = cmds.run
			runner := d.patrolConfig.Patrols.TierSweep.Runner
			switch {
			case tc.backend != "":
				runner.Backend = tc.backend
			case tc.noRunner:
				d.patrolConfig.Patrols.TierSweep.Runner = nil
			case tc.badSpec:
				spec.CPUs = 0
			}
			if err := os.MkdirAll(spec.OutDir, 0o700); err != nil {
				t.Fatal(err)
			}

			copied, err := d.tierSweepRunnerCollect(context.Background(), spec)

			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want an error = %v", err, tc.wantErr)
			}
			if copied != tc.wantCopied {
				t.Errorf("copied = %v, want %v", copied, tc.wantCopied)
			}
			if got := len(runnerCalls(cmds.ran, "cp")) > 0; got != tc.wantCopy {
				t.Errorf("a copy ran = %v, want %v: %q", got, tc.wantCopy, cmds.ran)
			}
			if cluster.runnerReads != tc.wantRunnerRead {
				t.Errorf("the run pod was read %d times, want %d", cluster.runnerReads, tc.wantRunnerRead)
			}
			wantFailedReadLog := "reading run " + spec.RunID + "'s runner container; last lines:"
			if got := strings.Contains(logs.String(), wantFailedReadLog); got != tc.wantFailedReadLog {
				t.Errorf("log holds %q = %v, want %v; log:\n%s", wantFailedReadLog, got, tc.wantFailedReadLog, logs.String())
			}
			if tc.wantCopied {
				if _, err := sweeprunner.Read(spec.OutDir, spec.Rig, spec.SHA); err != nil {
					t.Errorf("the copied result does not read back: %v", err)
				}
			}
		})
	}
}

// TestTierSweepRunnerProgress is the copy the wait makes while a run goes on: the
// Progress step's stdout is stored as progress.json in the run's output
// directory. A plan with no Progress step writes nothing, and so does a read
// that fails because the run has not written the record yet, or because its pod
// is not scheduled onto a host yet, its runner container is not started yet or
// has stopped, or the pod has already succeeded. A step that fails for any
// other reason, or prints what is not a JSON object, leaves the record
// the last poll stored. A failed step's error carries the stderr it printed,
// cut to its last 200 bytes.
func TestTierSweepRunnerProgress(t *testing.T) {
	t.Parallel()
	const earlier = `{"tiers":["integration"]}`
	const longStderrPrefix = "the-part-of-the-stderr-the-error-drops-"
	longStderr := longStderrPrefix + strings.Repeat("t", 200)
	cases := []struct {
		name          string
		backend       string
		progress      string
		failStep      bool
		progressErr   []byte
		noRunner      bool
		badSpec       bool
		wantExec      bool
		wantErr       bool
		wantErrText   string
		wantErrAbsent string
		wantFile      string
	}{
		{name: "a Progress step's stdout is stored as the run's progress record", progress: `{"tiers":["integration"],"running":"race"}`, wantExec: true, wantFile: `{"tiers":["integration"],"running":"race"}`},
		{name: "a plan with no Progress step writes nothing", backend: config.TierSweepRunnerDocker, wantFile: earlier},
		{name: "a read before the run writes progress.json is not a failure", failStep: true, progressErr: []byte("cat: /out/progress.json: No such file or directory\n"), wantExec: true, wantFile: earlier},
		{name: "a read of a pod not yet scheduled onto a host is not a failure", failStep: true, progressErr: []byte("error: unable to upgrade connection: pod gt-sweep-w-gastown does not have a host assigned\n"), wantExec: true, wantFile: earlier},
		{name: "the unscheduled-pod phrases match without regard to case", failStep: true, progressErr: []byte("Error: Unable To Upgrade Connection: Pod X Does Not Have A Host Assigned\n"), wantExec: true, wantFile: earlier},
		{name: "the unscheduled-pod phrase alone is still returned", failStep: true, progressErr: []byte("error: pod gt-sweep-w-gastown does not have a host assigned\n"), wantExec: true, wantErr: true, wantErrText: "does not have a host assigned", wantFile: earlier},
		{name: "a read of a pod whose runner container is not started yet is not a failure", failStep: true, progressErr: []byte("error: unable to upgrade connection: container not found (\"runner\")\n"), wantExec: true, wantFile: earlier},
		{name: "the runner-container phrases match without regard to case", failStep: true, progressErr: []byte("Error: Unable To Upgrade Connection: Container Not Found (\"Runner\")\n"), wantExec: true, wantFile: earlier},
		{name: "a container-not-found naming another container is still returned", failStep: true, progressErr: []byte("error: unable to upgrade connection: container not found (\"sidecar\")\n"), wantExec: true, wantErr: true, wantErrText: "container not found", wantFile: earlier},
		{name: "the container-not-found phrase alone is still returned", failStep: true, progressErr: []byte("error: container not found (\"runner\")\n"), wantExec: true, wantErr: true, wantErrText: "container not found", wantFile: earlier},
		{name: "a read of a pod whose runner container has stopped is not a failure", failStep: true, progressErr: []byte("error: unable to upgrade connection: rpc error: code = Unknown desc = container not running (6f4c9a)\n"), wantExec: true, wantFile: earlier},
		{name: "the container-not-running phrases match without regard to case", failStep: true, progressErr: []byte("Error: Unable To Upgrade Connection: Rpc Error: Code = Unknown Desc = Container Not Running (6f4c9a)\n"), wantExec: true, wantFile: earlier},
		{name: "the container-not-running phrase alone is still returned", failStep: true, progressErr: []byte("error: container not running (6f4c9a)\n"), wantExec: true, wantErr: true, wantErrText: "container not running", wantFile: earlier},
		{name: "the two container-not-running phrases on separate lines are still returned", failStep: true, progressErr: []byte("error: unable to upgrade connection\nerror: container not running (6f4c9a)\n"), wantExec: true, wantErr: true, wantErrText: "unable to upgrade connection", wantFile: earlier},
		{name: "a read of a pod that already succeeded is not a failure", failStep: true, progressErr: []byte("error: cannot exec into a container in a completed pod; current phase is Succeeded\n"), wantExec: true, wantFile: earlier},
		{name: "the succeeded-pod phrases match without regard to case", failStep: true, progressErr: []byte("Error: Cannot Exec Into A Container In A Completed Pod; Current Phase Is Succeeded\n"), wantExec: true, wantFile: earlier},
		{name: "a completed pod in the failed phase is still returned", failStep: true, progressErr: []byte("error: cannot exec into a container in a completed pod; current phase is Failed\n"), wantExec: true, wantErr: true, wantErrText: "current phase is Failed", wantFile: earlier},
		{name: "the completed-pod phrase alone is still returned", failStep: true, progressErr: []byte("error: cannot exec into a container in a completed pod\n"), wantExec: true, wantErr: true, wantErrText: "completed pod", wantFile: earlier},
		{name: "the succeeded phase alone is still returned", failStep: true, progressErr: []byte("error: current phase is Succeeded\n"), wantExec: true, wantErr: true, wantErrText: "current phase is Succeeded", wantFile: earlier},
		{name: "the completed-pod and succeeded phrases on separate lines are still returned", failStep: true, progressErr: []byte("error: cannot exec into a container in a completed pod\nerror: current phase is Succeeded\n"), wantExec: true, wantErr: true, wantErrText: "completed pod", wantFile: earlier},
		{name: "an upgrade failure naming another cause is still returned", failStep: true, progressErr: []byte("error: unable to upgrade connection: 404 Not Found\n"), wantExec: true, wantErr: true, wantErrText: "404 Not Found", wantFile: earlier},
		{name: "the two unscheduled-pod phrases on separate lines are still returned", failStep: true, progressErr: []byte("error: unable to upgrade connection\nerror: pod gt-sweep-w-gastown does not have a host assigned\n"), wantExec: true, wantErr: true, wantErrText: "unable to upgrade connection", wantFile: earlier},
		{name: "a failure naming another missing file is still returned", failStep: true, progressErr: []byte("error: stat /etc/kubernetes/admin.conf: no such file or directory\n"), wantExec: true, wantErr: true, wantErrText: "no such file or directory", wantFile: earlier},
		{name: "a failing Progress step is returned and keeps the stored record", progress: `{"tiers":["integration"],"running":"race"}`, failStep: true, progressErr: []byte("error: unable to upgrade connection"), wantExec: true, wantErr: true, wantErrText: "error: unable to upgrade connection", wantFile: earlier},
		{name: "a failing Progress step's long stderr is cut to its last 200 bytes", failStep: true, progressErr: []byte(longStderr), wantExec: true, wantErr: true, wantErrText: strings.Repeat("t", 200), wantErrAbsent: longStderrPrefix, wantFile: earlier},
		{name: "a failing Progress step with no stderr still names the exit status", failStep: true, progressErr: []byte{}, wantExec: true, wantErr: true, wantErrText: "exit status 1", wantErrAbsent: "stderr:", wantFile: earlier},
		{name: "a Progress step that prints no JSON object is refused and keeps the stored record", progress: "not json", wantExec: true, wantErr: true, wantFile: earlier},
		{name: "a missing runner block is refused and keeps the stored record", noRunner: true, wantErr: true, wantFile: earlier},
		{name: "a backend the daemon does not know is refused and keeps the stored record", backend: "podman", wantErr: true, wantFile: earlier},
		{name: "a spec no backend renders is refused and keeps the stored record", badSpec: true, wantErr: true, wantFile: earlier},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := atHour(time.Now(), 15)
			d, spec, _ := runnerKubernetesDaemon(t, now)
			cluster := &runnerCluster{t: t, progress: []byte(tc.progress), failProgress: tc.failStep, progressStderr: tc.progressErr}
			cmds := &runnerFakeCmds{answer: cluster.answer}
			d.execCmd = cmds.run
			switch {
			case tc.backend != "":
				d.patrolConfig.Patrols.TierSweep.Runner.Backend = tc.backend
			case tc.noRunner:
				d.patrolConfig.Patrols.TierSweep.Runner = nil
			case tc.badSpec:
				spec.CPUs = 0
			}
			if err := os.MkdirAll(spec.OutDir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(spec.OutDir, runProgressName)
			if err := os.WriteFile(path, []byte(earlier), 0o600); err != nil {
				t.Fatal(err)
			}

			err := d.tierSweepRunnerProgress(context.Background(), spec)

			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want an error = %v", err, tc.wantErr)
			}
			if tc.wantErrText != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErrText)) {
				t.Errorf("err = %v, want it to contain %q", err, tc.wantErrText)
			}
			if tc.wantErrAbsent != "" && err != nil && strings.Contains(err.Error(), tc.wantErrAbsent) {
				t.Errorf("err = %v, want it not to contain %q", err, tc.wantErrAbsent)
			}
			if got := len(runnerCalls(cmds.ran, "exec")) > 0; got != tc.wantExec {
				t.Errorf("a progress step ran = %v, want %v: %q", got, tc.wantExec, cmds.ran)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.wantFile {
				t.Errorf("progress.json = %q, want %q", got, tc.wantFile)
			}
		})
	}
}

// TestTierSweepRunnerProgressLoop is the copy the wait makes on each poll while
// the run goes on. Two failing Progress steps in a row are logged once for the
// run and change nothing: the wait still reaches the result. A single failing
// step logs nothing. A run that has ended does not call the step (gt-8rk2ql).
func TestTierSweepRunnerProgressLoop(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		goingReads    int
		flakyStatus   int
		progressFails bool
		failProgressN int
		wantExecs     int
		wantLogs      int
	}{
		{name: "a run going on two polls and ended on the third calls the step twice and logs a failure once", goingReads: 2, progressFails: true, wantExecs: 2, wantLogs: 1},
		{name: "a healthy Progress step on each poll logs nothing", goingReads: 2, wantExecs: 2},
		{name: "a run that has ended on the first read does not call the step", progressFails: true},
		{name: "a status read that fails does not call the step", flakyStatus: 1, progressFails: true},
		{name: "one failing read followed by a good one logs nothing", goingReads: 2, failProgressN: 1, wantExecs: 2, wantLogs: 0},
		{name: "one failing read and then the run has ended logs nothing", goingReads: 1, failProgressN: 1, wantExecs: 1, wantLogs: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := atHour(time.Now(), 15)
			d, spec, st := runnerKubernetesDaemon(t, now)
			result := runnerTestResult(spec, now)
			cluster := &runnerCluster{t: t, status: "Complete", result: &result, goingReads: tc.goingReads, flakyStatus: tc.flakyStatus, progress: []byte(`{"tiers":["integration"]}`), failProgress: tc.progressFails, failProgressN: tc.failProgressN}
			cmds := &runnerFakeCmds{answer: cluster.answer}
			d.execCmd = cmds.run
			var logs bytes.Buffer
			d.logger = log.New(&logs, "", 0)
			d.tierSweepSeams.pollInterval = time.Millisecond
			d.tierSweepSeams.budgetTimer = runnerBudgetNeverEnds

			stage := d.tierSweepRunRunner(context.Background(), st, spec)

			if stage.reason != "" {
				t.Fatalf("stage = %+v, want the result folded: a failing progress step must not end the wait", stage)
			}
			if !strings.Contains(stage.output, "integration GREEN passed=66") {
				t.Errorf("stage output does not carry the copied verdict:\n%s", stage.output)
			}
			// The Progress step is the exec into the runner container; the wait's
			// sidecar read execs into the dind container and the sync stage's exec
			// runs the chown, so neither is counted.
			if n := len(runnerCalls(cmds.ran, "exec", "-c", "runner")); n != tc.wantExecs {
				t.Errorf("progress steps = %d, want %d: %q", n, tc.wantExecs, cmds.ran)
			}
			want := "tier_sweep: gastown: reading run " + spec.RunID + "'s progress failed:"
			if n := strings.Count(logs.String(), want); n != tc.wantLogs {
				t.Errorf("progress failure lines = %d, want %d:\n%s", n, tc.wantLogs, logs.String())
			}
		})
	}
}

// TestTierSweepRunnerHostSummary pins the one mapping the recorded line has:
// a log directory under the engine's OutputDir moves to the same relative path
// in the host run directory; a line with no group, or a directory the backend
// does not bring home, is left as printed (gt-4lj2q). A path that walks up out
// of OutputDir with ".." is left as printed too: joining it would name a host
// path outside the run directory (gt-s7idr).
func TestTierSweepRunnerHostSummary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		summary string
		outDir  string
		want    string
	}{
		{
			name:    "a run path moves to the host run directory",
			summary: "tier-sweep: integration RED passed=1 failed=1 skipped=0 failed: ./internal/cmd (logs /out/logs/integration) in 2m1s",
			outDir:  "/host/runs/gastown-abc",
			want:    "tier-sweep: integration RED passed=1 failed=1 skipped=0 failed: ./internal/cmd (logs /host/runs/gastown-abc/logs/integration) in 2m1s",
		},
		{
			name:    "a line with no log group",
			summary: "tier-sweep: shell GREEN passed=3 failed=0 skipped=0 in 4s",
			outDir:  "/host/runs/gastown-abc",
			want:    "tier-sweep: shell GREEN passed=3 failed=0 skipped=0 in 4s",
		},
		{
			name:    "a directory outside the engine's output",
			summary: "tier-sweep: shell GREEN passed=3 failed=0 skipped=0 (logs /tmp/tier-sweep.x) in 4s",
			outDir:  "/host/runs/gastown-abc",
			want:    "tier-sweep: shell GREEN passed=3 failed=0 skipped=0 (logs /tmp/tier-sweep.x) in 4s",
		},
		{
			name:    "a path that walks up out of the engine's output",
			summary: "tier-sweep: shell GREEN passed=3 failed=0 skipped=0 (logs /out/../etc) in 4s",
			outDir:  "/host/runs/gastown-abc",
			want:    "tier-sweep: shell GREEN passed=3 failed=0 skipped=0 (logs /out/../etc) in 4s",
		},
		{
			name:    "a path that walks up after a subdirectory",
			summary: "tier-sweep: shell GREEN passed=3 failed=0 skipped=0 (logs /out/logs/../../x) in 4s",
			outDir:  "/host/runs/gastown-abc",
			want:    "tier-sweep: shell GREEN passed=3 failed=0 skipped=0 (logs /out/logs/../../x) in 4s",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tierSweepRunnerHostSummary(tc.summary, tc.outDir); got != tc.want {
				t.Errorf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}

// A run that wrote no logs leaves the reader's /out/logs absent, and the copy
// of it fails with "no such file": that is not the run's failure, so the copied
// result's verdicts stand and the collect reports no error. Any other copy
// failure is still the run's (gt-4lj2q).
func TestK8sCollectToleratesNoLogsDirectory(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, spec, st := runnerKubernetesDaemon(t, now)
	result := runnerTestResult(spec, now)
	cluster := &runnerCluster{t: t, status: "Complete", result: &result, noLogs: true}
	cmds := &runnerFakeCmds{answer: cluster.answer}
	d.execCmd = cmds.run

	stage := d.tierSweepRunRunner(context.Background(), st, spec)

	if stage.reason != "" {
		t.Fatalf("stage = %+v, want the copied result folded with no error: an absent logs directory is not a failure", stage)
	}
	for _, want := range []string{"integration GREEN passed=66", "race RED"} {
		if !strings.Contains(stage.output, want) {
			t.Errorf("stage output does not carry the copied verdict %q:\n%s", want, stage.output)
		}
	}
	if stage.exitCode != tierSweepRedExit {
		t.Errorf("exit code = %d, want the sweep's RED exit: the race tier is RED", stage.exitCode)
	}
	if _, err := sweeprunner.Read(spec.OutDir, spec.Rig, spec.SHA); err != nil {
		t.Errorf("the result was not brought home past the absent logs directory: %v", err)
	}
	if n := len(runnerCalls(cmds.ran, "cp")); n != 4 {
		t.Errorf("copies = %d, want the sync copy, the result, the attempted logs copy and the cache trim copy: %q", n, cmds.ran)
	}
}

// The summary the daemon records names the host directory the logs were copied
// to, not the engine's /out/logs, which the teardown removes with the claim
// (gt-4lj2q).
func TestTierSweepSummaryNamesTheHostLogPath(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	const shellSummary = "tier-sweep: shell GREEN passed=3 failed=0 skipped=0 (logs /tmp/tier-sweep.x)\n"
	cfg := runnerTestConfig(t)
	cfg.Backend = config.TierSweepRunnerKubernetes
	d, _ := runnerCycleDaemon(t, now, cfg, shellSummary)
	st := tierSweepStage{tiers: []string{"integration", "race"}, slot: true, rig: "gastown", tested: runnerTestSHA, budget: time.Second}
	spec, ok, err := d.tierSweepRunnerSpec(st)
	if err != nil || !ok {
		t.Fatalf("spec = %+v, ok = %v, err = %v; want the runner to take the stage", spec, ok, err)
	}
	result := runnerTestResult(spec, now)
	cmds := &runnerFakeCmds{answer: (&runnerCluster{t: t, status: "Complete", result: &result}).answer}
	d.execCmd = cmds.run

	cycle := d.startDogCycle("tier_sweep")
	defer cycle.close()
	if !d.runTierSweepRig(context.Background(), cycle, "gastown", now) {
		t.Fatal("the cycle deferred; both stages ran and reported")
	}

	race := tierSweepTestState(t, d, "gastown").Tiers["race"]
	if race.Verdict != tierSweepRed {
		t.Fatalf("race = %+v, want the RED the result names", race)
	}
	want := filepath.Join(spec.OutDir, sweeprunner.LogsDirName)
	if race.LogDir != want {
		t.Errorf("race log dir = %q, want the host run directory %q", race.LogDir, want)
	}
	if strings.HasPrefix(race.LogDir, sweeprunner.OutputDir+"/") {
		t.Errorf("race log dir = %q, want it away from the engine's %s: the teardown deletes that claim", race.LogDir, sweeprunner.OutputDir)
	}
	if out, err := os.ReadFile(race.Log); err != nil {
		t.Errorf("reading the stage log %q: %v", race.Log, err)
	} else if !strings.Contains(string(out), "tier-sweep: race RED") {
		t.Errorf("the stage log %q does not hold the result's summary line:\n%s", race.Log, out)
	}
}

// A cycle that ends while the run's status is being read defers the stage: the
// run is left going on its cluster for the next cycle to adopt, so its objects
// are not removed and nothing is judged (gt-2j3t7).
func TestTierSweepRunnerKubernetesCycleEndsDuringCollect(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, spec, st := runnerKubernetesDaemon(t, now)
	cluster := &runnerCluster{t: t, statusErr: true}
	cmds := &runnerFakeCmds{answer: cluster.answer}
	d.execCmd = cmds.run
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	stage := d.tierSweepRunRunner(ctx, st, spec)

	if !errors.Is(stage.err, context.Canceled) {
		t.Fatalf("stage = %+v, want the cycle's cancellation returned so the cycle defers", stage)
	}
	if stage.reason != "" {
		t.Errorf("stage reason = %q, want none: a cycle that ended the wait learned nothing about the tree", stage.reason)
	}
	// The sync stage removed its own pod while filling the claim, and the launch
	// removes a claim left under the run's own name before it applies its own; the
	// run's Job and the claim the launch applied must stay for the next cycle to
	// adopt, so the teardown's own-claim removal (--wait=false) must not run.
	for _, argv := range cmds.ran {
		fields := strings.Fields(argv)
		if !slices.Contains(fields, "delete") {
			continue
		}
		if slices.Contains(fields, "job") {
			t.Errorf("the run's Job was removed on a cycle that only ended the wait: %q", argv)
		}
		if slices.Contains(fields, sweeprunner.OutClaimName(spec)) && slices.Contains(fields, "--wait=false") {
			t.Errorf("the run's output claim was removed on a cycle that only ended the wait: %q", argv)
		}
	}
}

// runnerPriorityDeclineListing is what the priority preflight answers while a
// Forgejo pod runs at priority 0 under the sweep's class at 100: the run would
// outrank that pod.
const runnerPriorityDeclineListing = `{"kind":"List","items":[
{"kind":"PriorityClass","metadata":{"name":"gt-ci"},"value":100},
{"kind":"PriorityClass","metadata":{"name":"gt-ci-gate"},"value":200},
{"kind":"PriorityClass","metadata":{"name":"gt-control-plane"},"value":1000000},
{"kind":"Pod","metadata":{"name":"forgejo-abc","namespace":"forgejo"},"spec":{"priority":0}}]}`

// A preflight decline is not a failed run: nothing was attempted and nothing
// was learned about the tree, so the stage reports that it did not run and the
// cycle defers. The line naming the pod is logged at most once an hour while
// the reason stands, and at once again when the preflight clears and the
// decline re-arises inside that hour. The decline comes from the priority
// guard over the launcher's kubectl listing, the path a cycle really takes
// (gt-gg9hv.39).
func TestTierSweepRunnerPriorityDeclineDefers(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, _, _, logs := newTierSweepDaemon(t, now, "gastown")
	cfg := runnerTestConfig(t)
	cfg.Backend = config.TierSweepRunnerKubernetes
	d.patrolConfig.Patrols.TierSweep.Runner = cfg
	st := tierSweepStage{tiers: []string{"integration", "race"}, slot: true, rig: "gastown", tested: runnerTestSHA, budget: time.Minute}
	spec, ok, err := d.tierSweepRunnerSpec(st)
	if err != nil || !ok {
		t.Fatalf("spec = %+v, ok = %v, err = %v; want the runner to take the stage", spec, ok, err)
	}
	result := runnerTestResult(spec, now)
	cluster := &runnerCluster{t: t, status: "Complete", result: &result, priority: []byte(runnerPriorityDeclineListing)}
	d.execCmd = (&runnerFakeCmds{answer: cluster.answer}).run

	const line = "tier_sweep: not launching: pod forgejo/forgejo-abc"
	cycle := func() tierSweepStageResult {
		t.Helper()
		return d.tierSweepRunRunner(context.Background(), st, spec)
	}
	declined := func() {
		t.Helper()
		stage := cycle()
		if stage.ran {
			t.Fatalf("stage = %+v, want ran=false so the cycle defers rather than going red", stage)
		}
		if stage.err == nil {
			t.Error("the declined stage reports no error for the cycle's deferral line")
		}
	}

	declined()
	if got := strings.Count(logs.String(), line); got != 1 {
		t.Fatalf("the decline line appears %d times after the first cycle, want once:\n%s", got, logs.String())
	}

	// A second cycle inside the hour retries the launch and says nothing new.
	declined()
	if got := strings.Count(logs.String(), line); got != 1 {
		t.Errorf("the decline line appears %d times inside the hour, want it once:\n%s", got, logs.String())
	}

	clk, ok := d.clock.(*clockwork.FakeClock)
	if !ok {
		t.Fatalf("test clock = %T, want a fake clock to advance", d.clock)
	}

	// The preflight passes: the same launch path starts the run, so no decline
	// stands. Its result is removed so the next cycle launches instead of
	// folding this run's result.
	cluster.priority = nil
	clk.Advance(time.Minute)
	if stage := cycle(); !stage.ran {
		t.Fatalf("stage = %+v, want the run launched once the preflight passed", stage)
	}
	if err := os.Remove(filepath.Join(spec.OutDir, sweeprunner.ResultFileName)); err != nil {
		t.Fatalf("removing the launched run's result for the next cycle: %v", err)
	}

	// The decline re-arises inside the hour: it logs at once.
	cluster.priority = []byte(runnerPriorityDeclineListing)
	clk.Advance(time.Minute)
	declined()
	if got := strings.Count(logs.String(), line); got != 2 {
		t.Errorf("the decline line appears %d times after it cleared and re-arose, want it logged again at once:\n%s", got, logs.String())
	}

	// It still stands: the next report waits out the hour from that line.
	clk.Advance(30 * time.Minute)
	declined()
	if got := strings.Count(logs.String(), line); got != 2 {
		t.Errorf("the standing decline was logged again inside the hour:\n%s", logs.String())
	}
	clk.Advance(31 * time.Minute)
	declined()
	if got := strings.Count(logs.String(), line); got != 3 {
		t.Errorf("the decline line appears %d times after the hour, want the standing decline reported again:\n%s", got, logs.String())
	}
}

// TestTierSweepRunnerSpecTakesTheRunnerBlockFromConfigSpec: the Spec the daemon
// builds starts from sweeprunner.ConfigSpec, so each runner-block field equals
// the literal the config names; comparing against literals, not against
// ConfigSpec itself, fails when the builder drops a field (gt-zo7z6e). The CPU
// request is one of those fields: the real sweep Job asks for the cores the
// config names, and for its whole share when it names none (gt-o9gx83).
func TestTierSweepRunnerSpecTakesTheRunnerBlockFromConfigSpec(t *testing.T) {
	t.Parallel()
	d, _, _, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	cfg := runnerTestConfig(t)
	cfg.Backend = config.TierSweepRunnerKubernetes
	cfg.DindCPUs = 3
	cfg.RunnerCPURequest = 4
	cfg.Namespace = "gt-ci"
	cfg.ProtectedNamespaces = []string{"gt-sweeps", "kube-system"}
	d.patrolConfig.Patrols.TierSweep.Runner = cfg

	spec, ok, err := d.tierSweepRunnerSpec(tierSweepStage{tiers: []string{"integration"}, slot: true, rig: "gastown", tested: runnerTestSHA})
	if err != nil || !ok {
		t.Fatalf("spec = %+v, ok = %v, err = %v", spec, ok, err)
	}

	// The runner block's amounts and engine settings, as literals.
	if spec.CPUs != 8 || spec.MemoryGB != 24 || spec.Jobs != 4 || !spec.Dind || spec.DindCPUs != 3 {
		t.Errorf("the runner block's amounts = %+v, want CPUs 8, memoryGB 24, jobs 4, dind, dindCPUs 3", spec)
	}
	// Its namespaces, as literals: the setting above names them, so the config
	// defaults do not stand in.
	if spec.Context != "colima-gt-sbx" || spec.Namespace != "gt-ci" ||
		!slices.Equal(spec.ProtectedNamespaces, []string{"gt-sweeps", "kube-system"}) {
		t.Errorf("the runner block's namespaces = %+v, want context colima-gt-sbx, namespace gt-ci, protected [gt-sweeps kube-system]", spec)
	}
	// Only the stage's own fields come from the stage.
	if spec.Rig != "gastown" || spec.SHA != runnerTestSHA || !slices.Equal(spec.Tiers, []string{"integration"}) {
		t.Errorf("the stage's own fields are not set on the Spec: %+v", spec)
	}

	// The rendered runner container asks for the configured cores and keeps its
	// limit at the runner's whole share; with no request named, the Spec carries
	// 0 and the runner asks for the whole share (gt-o9gx83).
	for _, tc := range []struct {
		setting      int
		wantRequests string
	}{{4, "4"}, {0, "5"}} {
		cfg.RunnerCPURequest = tc.setting
		spec, ok, err := d.tierSweepRunnerSpec(tierSweepStage{tiers: []string{"integration"}, slot: true, rig: "gastown", tested: runnerTestSHA})
		if err != nil || !ok || spec.RunnerCPURequest != tc.setting {
			t.Fatalf("runnerCPURequest %d: spec = %+v, ok = %v, err = %v", tc.setting, spec, ok, err)
		}
		plan, err := sweeprunner.Kubernetes{}.Render(spec)
		if err != nil {
			t.Fatalf("runnerCPURequest %d: rendering the spec: %v", tc.setting, err)
		}
		var runner *sweeprunner.Container
		for i := range plan.Job.Spec.Template.Spec.Containers {
			if plan.Job.Spec.Template.Spec.Containers[i].Name == "runner" {
				runner = &plan.Job.Spec.Template.Spec.Containers[i]
			}
		}
		if runner == nil || runner.Resources == nil {
			t.Fatalf("runnerCPURequest %d: the rendered Job holds no runner container with resources", tc.setting)
		}
		if got := runner.Resources.Requests.CPU; got != tc.wantRequests {
			t.Errorf("runnerCPURequest %d: the runner requests %s CPUs, want %s", tc.setting, got, tc.wantRequests)
		}
		if got := runner.Resources.Limits.CPU; got != "5" {
			t.Errorf("runnerCPURequest %d: the runner's CPU limit is %s, want its whole share 5", tc.setting, got)
		}
	}
}

// TestTierSweepGoCacheProgSpec: a Spec the daemon builds from the runner block
// carries go_cache_prog_max_bytes, so the run's Go builds go through the cache
// program; with the setting omitted the field is 0 and the builds run as before
// (gt-v6i7s6).
func TestTierSweepGoCacheProgSpec(t *testing.T) {
	t.Parallel()
	d, _, _, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	cfg := runnerTestConfig(t)
	cfg.Backend = config.TierSweepRunnerKubernetes
	d.patrolConfig.Patrols.TierSweep.Runner = cfg
	stage := tierSweepStage{tiers: []string{"integration"}, slot: true, rig: "gastown", tested: runnerTestSHA}

	for _, tc := range []struct {
		name    string
		setting int
	}{
		{name: "with the setting", setting: 1073741824},
		{name: "without the setting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg.GoCacheProgMaxBytes = tc.setting
			spec, ok, err := d.tierSweepRunnerSpec(stage)
			if err != nil || !ok {
				t.Fatalf("spec = %+v, ok = %v, err = %v", spec, ok, err)
			}
			if spec.GoCacheProgMaxBytes != tc.setting {
				t.Errorf("GoCacheProgMaxBytes = %d, want %d from the runner block", spec.GoCacheProgMaxBytes, tc.setting)
			}
		})
	}
}

// TestTierSweepRunnerSpecInCluster: a daemon that decides it runs in a pod sets
// Spec.InCluster on every Spec it builds, asks the decision for the runner's
// context, and logs it once, not per Spec; a daemon that decides otherwise leaves
// it unset and logs nothing (gt-2by0ke).
func TestTierSweepRunnerSpecInCluster(t *testing.T) {
	t.Parallel()
	for _, inPod := range []bool{true, false} {
		d, _, _, logs := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
		cfg := runnerTestConfig(t)
		d.patrolConfig.Patrols.TierSweep.Runner = cfg
		var asked []string
		d.sweepInClusterFn = func(context string) bool {
			asked = append(asked, context)
			return inPod
		}
		for i := 0; i < 2; i++ {
			spec, ok, err := d.tierSweepRunnerSpec(tierSweepStage{tiers: []string{"integration"}, slot: true, rig: "gastown", tested: runnerTestSHA})
			if err != nil || !ok {
				t.Fatalf("inPod=%v: spec = %+v, ok = %v, err = %v", inPod, spec, ok, err)
			}
			if spec.InCluster != inPod {
				t.Errorf("inPod=%v: Spec.InCluster = %v", inPod, spec.InCluster)
			}
		}
		if len(asked) == 0 || asked[0] != cfg.Context {
			t.Errorf("inPod=%v: the decision was asked for %q, want the runner's context %q", inPod, asked, cfg.Context)
		}
		want := 0
		if inPod {
			want = 1
		}
		if n := strings.Count(logs.String(), "sweep runner: in-cluster, context "+cfg.Context+" not used"); n != want {
			t.Errorf("inPod=%v: the in-cluster line was logged %d times, want %d\n%s", inPod, n, want, logs.String())
		}
	}
}

// TestTierSweepRunnerSpecCarriesTheSweepNamespace: the Spec the daemon builds
// names the namespace from tier_sweep.runner.namespace, and the default is the
// namespace the render binds the sweep role in (gt-42xdun).
func TestTierSweepRunnerSpecCarriesTheSweepNamespace(t *testing.T) {
	t.Parallel()
	if config.DefaultSweepNamespace != k8sdaemon.SweepNamespace {
		t.Fatalf("config.DefaultSweepNamespace = %q, want the render's sweep namespace %q", config.DefaultSweepNamespace, k8sdaemon.SweepNamespace)
	}
	for _, tc := range []struct{ name, setting, want string }{
		{"the default", "", k8sdaemon.SweepNamespace},
		{"the setting", "gt-ci", "gt-ci"},
	} {
		d, _, _, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
		cfg := runnerTestConfig(t)
		cfg.Namespace = tc.setting
		d.patrolConfig.Patrols.TierSweep.Runner = cfg
		spec, ok, err := d.tierSweepRunnerSpec(tierSweepStage{tiers: []string{"integration"}, slot: true, rig: "gastown", tested: runnerTestSHA})
		if err != nil || !ok {
			t.Fatalf("%s: spec = %+v, ok = %v, err = %v", tc.name, spec, ok, err)
		}
		if spec.Namespace != tc.want {
			t.Errorf("%s: Spec.Namespace = %q, want %q", tc.name, spec.Namespace, tc.want)
		}
	}
}

// TestTierSweepRunnerSpecCarriesDindCPUs: the Spec carries
// tier_sweep.runner.dind_cpus, and the Kubernetes render gives the dind sidecar
// that share: the setting when it names one, the default share when it names
// none (gt-esfo9p).
func TestTierSweepRunnerSpecCarriesDindCPUs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		setting, want int
	}{
		{"unset is the render's default", 0, config.SweepDindCPUs},
		{"the setting", 3, 3},
	} {
		d, _, _, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
		cfg := runnerTestConfig(t)
		cfg.Backend = config.TierSweepRunnerKubernetes
		cfg.DindCPUs = tc.setting
		d.patrolConfig.Patrols.TierSweep.Runner = cfg

		spec, ok, err := d.tierSweepRunnerSpec(tierSweepStage{tiers: []string{"integration"}, slot: true, rig: "gastown", tested: runnerTestSHA})
		if err != nil || !ok {
			t.Fatalf("%s: spec = %+v, ok = %v, err = %v", tc.name, spec, ok, err)
		}
		if spec.DindCPUs != tc.setting {
			t.Errorf("%s: Spec.DindCPUs = %d, want the setting %d", tc.name, spec.DindCPUs, tc.setting)
		}

		plan, err := sweeprunner.Kubernetes{}.Render(spec)
		if err != nil {
			t.Fatalf("%s: rendering the spec: %v", tc.name, err)
		}
		pod := plan.Job.Spec.Template.Spec
		var dind *sweeprunner.Container
		for i := range pod.InitContainers {
			if pod.InitContainers[i].Name == "dind" {
				dind = &pod.InitContainers[i]
			}
		}
		if dind == nil {
			t.Fatalf("%s: the rendered Job's initContainers %+v hold no dind sidecar", tc.name, pod.InitContainers)
		}
		if dind.Resources == nil {
			t.Fatalf("%s: the dind sidecar renders no resources, so its CPU share is unbounded", tc.name)
		}
		if got, want := dind.Resources.Requests.CPU, strconv.Itoa(tc.want); got != want {
			t.Errorf("%s: the rendered dind sidecar requests %s CPUs, want %s: the render must give the sidecar the configured share, or the default when the block names none", tc.name, got, want)
		}
	}
}
