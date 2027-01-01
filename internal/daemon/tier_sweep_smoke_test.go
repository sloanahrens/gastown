package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// TestClassifySweepSmoke pins what each launch result names: started, busy
// while a sweep Job holds the rig, declined by the capacity preflight, and
// failed with the error's first line only.
func TestClassifySweepSmoke(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		launch tierSweepLaunch
		want   sweepSmokeRecord
	}{
		{"started", tierSweepLaunch{exitCode: 0}, sweepSmokeRecord{Outcome: "started"}},
		{"busy", tierSweepLaunch{exitCode: -1, err: &sweeprunner.ActiveJob{Name: "sweep-gastown-abc"}}, sweepSmokeRecord{Outcome: "busy"}},
		{"declined", tierSweepLaunch{exitCode: -1, declined: true}, sweepSmokeRecord{Outcome: "declined"}},
		{"failed keeps the first line", tierSweepLaunch{exitCode: -1, err: errors.New("sync step: signal: killed\nsecond line")}, sweepSmokeRecord{Outcome: "failed", Detail: "sync step: signal: killed"}},
		{"failed with an empty first line keeps no detail", tierSweepLaunch{exitCode: -1, err: errors.New("\nsecond line")}, sweepSmokeRecord{Outcome: "failed"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := classifySweepSmoke(tc.launch); got != tc.want {
				t.Errorf("classifySweepSmoke(%+v) = %+v, want %+v", tc.launch, got, tc.want)
			}
		})
	}
}

// sweepSmokeCase is one launch the smoke is run against: the daemon state it
// starts from, the launch it is given, and what the record, the launch count
// and the stop count must then be. detailSet says the Detail must only be
// non-empty: its text is the sweeprunner validator's, not this test's, so the
// row does not pin it.
type sweepSmokeCase struct {
	name      string
	setup     func(*Daemon)
	launch    tierSweepLaunch
	tiers     string
	detailSet bool
	stops     int
	want      sweepSmokeRecord
}

// TestSweepSmokeLaunch pins the record each launch gives, the stop count it
// carries, that one launch runs over the first stage the runner takes at the
// main tip, and that a launch which cannot be rendered fails before it launches.
// The launch writes no result, so a smoke that waited for one
// trips the hang guard.
func TestSweepSmokeLaunch(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	runSweepSmokeCases(t, now, []sweepSmokeCase{
		{"started", nil, tierSweepLaunch{exitCode: 0}, "integration,race", false, 1, sweepSmokeRecord{Time: now, Outcome: "started"}},
		{"busy", nil, tierSweepLaunch{exitCode: -1, err: &sweeprunner.ActiveJob{Name: "sweep-gastown-abc"}}, "integration,race", false, 0, sweepSmokeRecord{Time: now, Outcome: "busy"}},
		{"declined", nil, tierSweepLaunch{exitCode: -1, declined: true}, "integration,race", false, 1, sweepSmokeRecord{Time: now, Outcome: "declined"}},
		{"failed", nil, tierSweepLaunch{exitCode: -1, err: errors.New("killed\nmore")}, "integration,race", false, 1, sweepSmokeRecord{Time: now, Outcome: "failed", Detail: "killed"}},
		{"main unreadable", func(d *Daemon) {
			d.tierSweepSeams.localMainSHA = func(string) (string, error) { return "", errors.New("boom") }
		}, tierSweepLaunch{}, "", false, 0, sweepSmokeRecord{Time: now, Outcome: "failed", Detail: "boom"}},
		{"runner cannot render", func(d *Daemon) { d.patrolConfig.Patrols.TierSweep.Runner.CPUs = 0 }, tierSweepLaunch{}, "", true, 0, sweepSmokeRecord{Time: now, Outcome: "failed"}},
		{"no runner", func(d *Daemon) { d.patrolConfig.Patrols.TierSweep.Runner = nil }, tierSweepLaunch{}, "", false, 0, sweepSmokeRecord{Time: now, Outcome: "failed", Detail: "no runner is configured for the rig's sweep"}},
	})
}

// TestSweepSmokeLaunchStops keeps its own -run name proving the stop contract:
// it runs the started case through the same harness as the table, so a smoke
// that skips its stop fails the stop count here too.
func TestSweepSmokeLaunchStops(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	runSweepSmokeCases(t, now, []sweepSmokeCase{{
		name:   "started",
		launch: tierSweepLaunch{exitCode: 0},
		tiers:  "integration,race",
		stops:  1,
		want:   sweepSmokeRecord{Time: now, Outcome: "started"},
	}})
}

// runSweepSmokeCases runs each case on a temp-town daemon whose runner takes the
// integration and race stage at runnerTestSHA, and asserts the record, the
// launch and the stop count together.
func runSweepSmokeCases(t *testing.T, now time.Time, cases []sweepSmokeCase) {
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// A temp-town daemon whose runner takes the integration and race
			// stage at runnerTestSHA.
			d, _, _, _ := newTierSweepDaemon(t, now, "gastown")
			d.patrolConfig.Patrols.TierSweep.Runner = runnerTestConfig(t)
			d.tierSweepSeams.localMainSHA = func(string) (string, error) { return runnerTestSHA, nil }
			if tc.setup != nil {
				tc.setup(d)
			}
			// A run that waited would read the run's status through a subprocess
			// and write its launch record into the output directory; the smoke does
			// neither, so either one is a failure here (om finding 337a6914fe0f).
			d.execCmd = func(cmd *exec.Cmd) ([]byte, []byte, error) {
				t.Errorf("the smoke ran %v: it only launches and never reads a run's status", cmd.Args)
				return nil, nil, errors.New("unexpected command")
			}
			// A spent budget ends any wait at once, so a smoke that waited returns
			// with its launch record on disk and fails the directory check below
			// instead of hanging; the hang guard stays as the backstop.
			d.tierSweepSeams.budgetTimer = func(time.Duration) (<-chan time.Time, func()) { return runnerBudgetSpent(0) }
			launches, stops, st, outDir := 0, 0, tierSweepStage{}, ""
			var launched sweeprunner.Spec
			d.tierSweepSeams.launch = func(_ context.Context, s tierSweepStage, sp sweeprunner.Spec) tierSweepLaunch {
				launches++
				st, outDir, launched = s, sp.OutDir, sp
				l := tc.launch
				l.stop = func() { stops++ }
				return l
			}
			returned := make(chan sweepSmokeRecord, 1)
			go func() { returned <- d.sweepSmokeLaunch(context.Background(), "gastown") }()
			var rec sweepSmokeRecord
			select {
			case rec = <-returned:
			case <-time.After(10 * time.Second): //testpolicy:allow no-sleep — a hang guard only: the launch writes no result, so a smoke that waits for one fails here rather than hanging the test
				t.Fatal("sweepSmokeLaunch waited for the run's result")
			}
			detailOK := rec.Detail == tc.want.Detail
			if tc.detailSet {
				detailOK = rec.Detail != ""
			}
			if rec.Time != tc.want.Time || rec.Outcome != tc.want.Outcome || !detailOK {
				if tc.detailSet {
					t.Errorf("sweepSmokeLaunch = %+v, want outcome %q with a non-empty detail", rec, tc.want.Outcome)
				} else {
					t.Errorf("sweepSmokeLaunch = %+v, want %+v", rec, tc.want)
				}
			}
			if (launches == 1) != (tc.tiers != "") || strings.Join(st.tiers, ",") != tc.tiers || launches == 1 && st.tested != runnerTestSHA {
				t.Errorf("launches = %d, stage %+v; want the launch of tiers %q at the main tip, or none", launches, st, tc.tiers)
			}
			if entries, err := os.ReadDir(outDir); outDir != "" && err == nil && len(entries) > 0 {
				t.Errorf("the output directory %s holds %d entries after the smoke, want none: a launch record means the smoke ran the waiting stage", outDir, len(entries))
			}
			if launches == 1 && (launched.RunID != tierSweepRunnerRunID(st.rig, st.tested, st.tiers)+"-smoke" ||
				filepath.Base(launched.OutDir) != launched.RunID) {
				t.Errorf("smoke launched run %q writing to %q, want a run of its own named beside the sweep's", launched.RunID, launched.OutDir)
			}
			if stops != tc.stops {
				t.Errorf("stop ran %d times, want %d", stops, tc.stops)
			}
		})
	}
}

// TestSweepSmokeLogsItsOutcome pins the one line each launch writes: the
// start-up launch smoke, the rig, the run, the outcome with its detail, and
// whether the smoke removed the run.
func TestSweepSmokeLogsItsOutcome(t *testing.T) {
	t.Parallel()
	d, _, _, logs := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.patrolConfig.Patrols.TierSweep.Runner = runnerTestConfig(t)
	d.tierSweepSeams.localMainSHA = func(string) (string, error) { return runnerTestSHA, nil }
	next := tierSweepLaunch{}
	d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, _ sweeprunner.Spec) tierSweepLaunch {
		next.stop = func() {}
		return next
	}
	wantRun := tierSweepRunnerRunID("gastown", runnerTestSHA, []string{"integration", "race"}) + "-smoke"
	logOf := func(l tierSweepLaunch, want string) {
		next = l
		logs.Reset()
		d.sweepSmokeLaunch(context.Background(), "gastown")
		if got := logs.String(); got != "tier_sweep: start-up launch smoke: gastown: run "+wantRun+" "+want+"\n" {
			t.Errorf("log = %q, want one line ending %q", got, want)
		}
	}
	logOf(tierSweepLaunch{exitCode: 0}, "started; run removed")
	logOf(tierSweepLaunch{exitCode: -1, err: &sweeprunner.ActiveJob{Name: "sweep-x"}}, "busy; run not removed")
	logOf(tierSweepLaunch{exitCode: -1, err: errors.New("killed\nmore")}, "failed (killed); run removed")
}

// TestSweepSmokeLogsAFailureBeforeLaunch pins the log of a smoke that fails
// before the runner: its tier_sweep line names the rig and detail, and other
// no-run outcomes stay silent.
func TestSweepSmokeLogsAFailureBeforeLaunch(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	for _, tc := range []struct {
		name string
		busy bool
		main error
		want string
	}{
		{"failed before launch", false, errors.New("boom\nmore"), "tier_sweep: start-up launch smoke: gastown: failed (boom)\n"},
		{"busy before launch stays silent", true, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, _, logs := newTierSweepDaemon(t, now, "gastown")
			d.patrolConfig.Patrols.TierSweep.Runner = runnerTestConfig(t)
			d.tierSweepSeams.localMainSHA = func(string) (string, error) { return runnerTestSHA, tc.main }
			if tc.busy {
				if err := writeTierSweepInFlight(d.config.TownRoot, "gastown", tierSweepInFlightMark{SHA: "abc123", Started: now.Add(-time.Minute)}); err != nil {
					t.Fatalf("write mark: %v", err)
				}
			}
			d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
				return tierSweepLaunch{exitCode: 0}
			}
			logs.Reset()
			d.sweepSmokeLaunch(context.Background(), "gastown")
			if got := logs.String(); got != tc.want {
				t.Errorf("log = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSweepSmokeLeavesASweepsRunAlone: the smoke's run has a name of its own, so
// a sweep Job of the same rig, commit and tiers that is running is a foreign Job
// to it. The claim guard refuses it as busy and the smoke removes nothing, where
// a shared run id let the launch adopt that Job and its stop take the running
// sweep down.
func TestSweepSmokeLeavesASweepsRunAlone(t *testing.T) {
	t.Parallel()
	g := newGuardFixture(t, atHour(time.Now(), 15))
	g.d.tierSweepSeams.localMainSHA = func(string) (string, error) { return runnerTestSHA, nil }
	running := sweeprunner.JobName(g.spec)
	g.cluster.jobs = running + "\n"

	rec := g.d.sweepSmokeLaunch(context.Background(), "gastown")

	if rec.Outcome != "busy" {
		t.Errorf("smoke outcome = %q, want busy: a running sweep of this rig must be a foreign Job", rec.Outcome)
	}
	for _, ran := range g.cmds.ran {
		if strings.Contains(ran, " delete ") {
			t.Errorf("the smoke ran %q, want no delete: it must leave the running sweep alone", ran)
		}
	}
}

// TestSweepSmokeSparesAnInterruptedSweep: a sweep mark younger than the run
// budget is an interrupted cycle whose finished Job's output claims wait for the
// resumed cycle. The smoke records busy naming the commit and launches nothing;
// no mark, an old one, or an unreadable one (logged) launches as before.
func TestSweepSmokeSparesAnInterruptedSweep(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	for _, tc := range []struct {
		name     string
		started  time.Time
		unread   bool
		launches int
		outcome  string
	}{
		{"young mark", now.Add(-time.Minute), false, 0, "busy"},
		{"no mark", time.Time{}, false, 1, "started"},
		{"mark at the budget", now.Add(-tierSweepRunBudget), false, 1, "started"},
		{"unreadable mark", time.Time{}, true, 1, "started"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, _, logs := newTierSweepDaemon(t, now, "gastown")
			d.patrolConfig.Patrols.TierSweep.Runner = runnerTestConfig(t)
			d.tierSweepSeams.localMainSHA = func(string) (string, error) { return runnerTestSHA, nil }
			switch {
			case tc.unread:
				plantMark(t, tierSweepInFlightPath(d.config.TownRoot, "gastown"), "{not json", false)
			case !tc.started.IsZero():
				writeErr := writeTierSweepInFlight(d.config.TownRoot, "gastown", tierSweepInFlightMark{SHA: "abc123", Started: tc.started})
				if writeErr != nil {
					t.Fatalf("write mark: %v", writeErr)
				}
			}
			launches := 0
			d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
				launches++
				return tierSweepLaunch{exitCode: 0}
			}
			rec := d.sweepSmokeLaunch(context.Background(), "gastown")
			named := tc.outcome == "busy" && strings.Contains(rec.Detail, "abc123")
			if launches != tc.launches || !rec.Time.Equal(now) || rec.Outcome != tc.outcome || tc.outcome == "busy" && !named {
				t.Errorf("sweepSmokeLaunch = %+v after %d launches, want %s with the marked commit named when it spared the sweep (%q)",
					rec, launches, tc.outcome, rec.Detail)
			}
			if logged := strings.Contains(logs.String(), "mark not read"); logged != tc.unread {
				t.Errorf("log = %q, want the unreadable mark named: %v", logs.String(), tc.unread)
			}
		})
	}
}

// TestSweepSmokeDeclinedBesideAnotherSweep: a declined launch is recorded busy
// when another configured sweep rig's mark is young, naming it and its commit;
// no mark, an old one or an unreadable one (logged) leaves it
// declined.
func TestSweepSmokeDeclinedBesideAnotherSweep(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	for _, tc := range []struct {
		name    string
		started time.Time
		unread  bool
		outcome string
	}{
		{"young mark", now.Add(-time.Minute), false, "busy"},
		{"no mark", time.Time{}, false, "declined"},
		{"mark at the budget", now.Add(-tierSweepRunBudget), false, "declined"},
		{"unreadable mark", time.Time{}, true, "declined"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, _, logs := newTierSweepDaemon(t, now, "gastown", "devops")
			d.patrolConfig.Patrols.TierSweep.Rigs = []string{"gastown", "devops"}
			d.patrolConfig.Patrols.TierSweep.Runner = runnerTestConfig(t)
			d.tierSweepSeams.localMainSHA = func(string) (string, error) { return runnerTestSHA, nil }
			switch {
			case tc.unread:
				plantMark(t, tierSweepInFlightPath(d.config.TownRoot, "devops"), "{not json", false)
			case !tc.started.IsZero():
				if err := writeTierSweepInFlight(d.config.TownRoot, "devops", tierSweepInFlightMark{SHA: "def456", Started: tc.started}); err != nil {
					t.Fatalf("write mark: %v", err)
				}
			}
			launches, stops := 0, 0
			d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
				launches++
				return tierSweepLaunch{exitCode: -1, declined: true, stop: func() { stops++ }}
			}
			rec := d.sweepSmokeLaunch(context.Background(), "gastown")
			named := strings.Contains(rec.Detail, "devops") && strings.Contains(rec.Detail, "def456")
			if launches != 1 || !rec.Time.Equal(now) || rec.Outcome != tc.outcome || tc.outcome == "busy" && !named {
				t.Errorf("sweepSmokeLaunch = %+v after %d launches, want %s naming the other rig and its commit when busy (%q)",
					rec, launches, tc.outcome, rec.Detail)
			}
			if stops != 1 {
				t.Errorf("stop ran %d times, want 1: a declined launch made nothing and stops as before", stops)
			}
			if logged := strings.Contains(logs.String(), "not read"); logged != tc.unread {
				t.Errorf("log = %q, want the unreadable other-rig mark named: %v", logs.String(), tc.unread)
			}
		})
	}
}

// TestSweepSmokeHoldsTheSweepGuard: the smoke holds the cycle's single-flight
// guard from before its launch to after its stop. A cycle holding it is not run
// beside: nothing launches, the record says busy naming the cycle, guard held.
func TestSweepSmokeHoldsTheSweepGuard(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	for _, cycle := range []bool{true, false} {
		t.Run(fmt.Sprintf("a cycle holds the guard: %v", cycle), func(t *testing.T) {
			t.Parallel()
			g := newGuardFixture(t, now)
			g.d.tierSweepSeams.localMainSHA = func(string) (string, error) { return runnerTestSHA, nil }
			g.d.tierSweepRunning.Store(cycle)
			launches, held := 0, [2]bool{}
			g.d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
				launches++
				held[0] = g.d.tierSweepRunning.Load() && g.d.tierSweepStartedAt.Load() != 0
				return tierSweepLaunch{exitCode: 0, stop: func() { held[1] = g.d.tierSweepRunning.Load() }}
			}
			g.d.recordSweepSmokeAtStart(context.Background(), now.Add(-time.Minute))
			data, err := os.ReadFile(sweepSmokeRecordPath(g.d.config.TownRoot))
			if err != nil {
				t.Fatalf("read record: %v", err)
			}
			var got sweepSmokeRecord
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("decode record %s: %v", data, err)
			}
			if (got.Outcome == "busy") != cycle || (launches == 0) != cycle ||
				strings.Contains(got.Detail, "holds the guard") != cycle ||
				g.d.tierSweepRunning.Load() != cycle || !cycle && !(held[0] && held[1]) {
				t.Errorf("record %+v after %d launches, guard %v, held %v; want busy with the cycle named and its guard held, else started holding it through the stop",
					got, launches, g.d.tierSweepRunning.Load(), held)
			}
		})
	}
}

// TestSweepSmokeRecord pins the record the daemon's start writes: with tier_sweep
// active and a runner, one launch of the first stage leaves launch-smoke.json
// with its outcome, the launch time and the daemon's start. With tier_sweep
// disabled, or with no runner, nothing is launched and nothing is written.
func TestSweepSmokeRecord(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	daemonStart := now.Add(-time.Minute)
	for _, tc := range []struct {
		name     string
		setup    func(*Daemon)
		launches int
		want     *sweepSmokeRecord
	}{
		{"active", nil, 1, &sweepSmokeRecord{Time: now, DaemonStart: daemonStart, Outcome: "started"}},
		{"disabled", func(d *Daemon) { d.patrolConfig.Patrols.TierSweep.Enabled = false }, 0, nil},
		{"no runner", func(d *Daemon) { d.patrolConfig.Patrols.TierSweep.Runner = nil }, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, _, _ := newTierSweepDaemon(t, now, "gastown")
			d.patrolConfig.Patrols.TierSweep.Runner = runnerTestConfig(t)
			d.tierSweepSeams.localMainSHA = func(string) (string, error) { return runnerTestSHA, nil }
			if tc.setup != nil {
				tc.setup(d)
			}
			launches := 0
			d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
				launches++
				return tierSweepLaunch{exitCode: 0}
			}
			d.recordSweepSmokeAtStart(context.Background(), daemonStart)
			if launches != tc.launches {
				t.Errorf("launches = %d, want %d", launches, tc.launches)
			}
			data, err := os.ReadFile(sweepSmokeRecordPath(d.config.TownRoot))
			if tc.want == nil {
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("record read = %v, want no record file", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("read record: %v", err)
			}
			var got sweepSmokeRecord
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("decode record %s: %v", data, err)
			}
			if !got.Time.Equal(tc.want.Time) || !got.DaemonStart.Equal(tc.want.DaemonStart) ||
				got.Outcome != tc.want.Outcome || got.Detail != tc.want.Detail {
				t.Errorf("record = %+v, want %+v", got, *tc.want)
			}
		})
	}
}

// TestRecordSweepSmokeAtStartIsAwaited: the start-time smoke launch runs on a
// tracked goroutine, so waitForSweepSmoke does not return while the launch is
// blocked and returns once it is released, with the record written; a launch
// still blocked at the bound is named and left behind.
func TestRecordSweepSmokeAtStartIsAwaited(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	daemonStart := now.Add(-time.Minute)
	// aBlockedSmoke is a daemon whose smoke launch signals launchStarted, then
	// blocks until release is closed.
	aBlockedSmoke := func(t *testing.T) (*Daemon, *bytes.Buffer, chan struct{}, chan struct{}) {
		t.Helper()
		d, _, _, logs := newTierSweepDaemon(t, now, "gastown")
		d.ctx = context.Background()
		d.patrolConfig.Patrols.TierSweep.Runner = runnerTestConfig(t)
		d.tierSweepSeams.localMainSHA = func(string) (string, error) { return runnerTestSHA, nil }
		release := make(chan struct{})
		launchStarted := make(chan struct{})
		d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
			close(launchStarted)
			blockUntil(t, "the smoke release", release)
			return tierSweepLaunch{exitCode: 0}
		}
		return d, logs, release, launchStarted
	}

	t.Run("the wait joins the launch", func(t *testing.T) {
		t.Parallel()
		d, _, release, launchStarted := aBlockedSmoke(t)
		// The bound is beyond the test, so only the launch finishing returns it.
		d.sweepSmokeWait = signalWait
		d.startSweepSmoke(daemonStart)
		reached(t, "the smoke launch", launchStarted)

		begun := make(chan struct{})
		d.sweepSmokeWaitBegun = func() { close(begun) }
		waited := make(chan struct{})
		go func() {
			d.waitForSweepSmoke()
			close(waited)
		}()
		reached(t, "the wait", begun)
		select {
		case <-waited:
			t.Fatal("waitForSweepSmoke returned while the launch was blocked")
		default:
		}
		close(release)
		within(t, signalWait, "the wait after the release", waited)

		data, err := os.ReadFile(sweepSmokeRecordPath(d.config.TownRoot))
		if err != nil {
			t.Fatalf("read record after the wait returned: %v", err)
		}
		var got sweepSmokeRecord
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("decode record %s: %v", data, err)
		}
		if got.Outcome != "started" || !got.DaemonStart.Equal(daemonStart) {
			t.Errorf("record after the wait = %+v, want started stamped with the daemon's start %v", got, daemonStart)
		}
	})

	t.Run("a launch past the bound is logged and left behind", func(t *testing.T) {
		t.Parallel()
		d, logs, release, launchStarted := aBlockedSmoke(t)
		d.sweepSmokeWait = 20 * time.Millisecond
		d.startSweepSmoke(daemonStart)
		reached(t, "the smoke launch", launchStarted)

		d.waitForSweepSmoke()
		if got := logs.String(); !strings.HasPrefix(got, "tier_sweep: ") || !strings.Contains(got, "still running 20ms after the wait") {
			t.Errorf("waitForSweepSmoke returned without naming the tier_sweep line of the launch it left behind:\n%s", got)
		}
		// Release and join so the record write finishes inside the test's town.
		close(release)
		d.sweepSmokeWait = signalWait
		d.waitForSweepSmoke()
	})
}

// TestSweepSmokeRecordWriteError pins that a record the daemon cannot write is
// logged and the start goes on: the launch still ran, and the log names the
// failed write.
func TestSweepSmokeRecordWriteError(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, _, _, logs := newTierSweepDaemon(t, now, "gastown")
	d.patrolConfig.Patrols.TierSweep.Runner = runnerTestConfig(t)
	d.tierSweepSeams.localMainSHA = func(string) (string, error) { return runnerTestSHA, nil }
	// The record's directory is a file, so the write cannot create it.
	runtimeDir := filepath.Dir(sweepSmokeRecordPath(d.config.TownRoot))
	if err := os.MkdirAll(filepath.Dir(runtimeDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runtimeDir, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	launches := 0
	d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
		launches++
		return tierSweepLaunch{exitCode: 0}
	}
	d.recordSweepSmokeAtStart(context.Background(), now.Add(-time.Minute))
	if launches != 1 {
		t.Errorf("launches = %d, want 1: a failed record write must not stop the launch", launches)
	}
	if got := logs.String(); !strings.HasPrefix(got, "tier_sweep: ") || !strings.Contains(got, "launch smoke record not written") {
		t.Errorf("log = %q, want a tier_sweep line naming the failed record write", got)
	}
}

// TestShutdownWaitsForSweepSmoke: shutdown cancels the daemon context, which
// ends the start-time smoke launch, and joins the launch's tracked goroutine
// before it goes on, so the record the goroutine writes is on disk when
// shutdown returns.
func TestShutdownWaitsForSweepSmoke(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	daemonStart := now.Add(-time.Minute)
	d, _, _, _ := newTierSweepDaemon(t, now, "gastown")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d.ctx, d.cancel = ctx, cancel
	d.patrolConfig.Patrols.TierSweep.Runner = runnerTestConfig(t)
	d.tierSweepSeams.localMainSHA = func(string) (string, error) { return runnerTestSHA, nil }
	// The bound is beyond the test, so only the launch ending on the cancel
	// returns the wait.
	d.sweepSmokeWait = signalWait
	d.tierSweepSeams.launch = func(ctx context.Context, _ tierSweepStage, _ sweeprunner.Spec) tierSweepLaunch {
		blockUntil(t, "the daemon context to be canceled", ctx.Done())
		return tierSweepLaunch{exitCode: 0}
	}
	d.startSweepSmoke(daemonStart)

	// begun closes only when shutdown calls the wait; without that call the
	// launch's goroutine is left running and the record never reaches disk
	// before shutdown returns (the mutation this bead guards).
	begun := make(chan struct{})
	d.sweepSmokeWaitBegun = func() { close(begun) }
	done := make(chan error, 1)
	go func() { done <- d.shutdown(&State{Running: true}) }()
	reached(t, "the smoke wait during shutdown", begun)
	if err := within(t, 5*time.Second, "shutdown", done); err != nil {
		t.Fatalf("shutdown: %v", err)
	}

	data, err := os.ReadFile(sweepSmokeRecordPath(d.config.TownRoot))
	if err != nil {
		t.Fatalf("read the smoke record after shutdown returned: %v", err)
	}
	var got sweepSmokeRecord
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode record %s: %v", data, err)
	}
	if got.Outcome != "started" || !got.DaemonStart.Equal(daemonStart) {
		t.Errorf("record after shutdown = %+v, want started stamped with the daemon's start %v", got, daemonStart)
	}
}

// TestPatrolGuardTierSweepSmoke: the start-time smoke launch's first outside
// effect, the origin/main read, panics; the guard records it under
// patrol:tier_sweep_smoke and the process survives. Without the guard line in
// the smoke goroutine the panic ends the test binary, so the row fails.
func TestPatrolGuardTierSweepSmoke(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		now := atHour(time.Now(), 15)
		d, _, _, _ := newTierSweepDaemon(t, now, "gastown")
		d.ctx = context.Background()
		d.patrolConfig.Patrols.TierSweep.Runner = runnerTestConfig(t)
		d.tierSweepSeams.localMainSHA = func(string) (string, error) {
			panic("smoke boom")
		}

		d.startSweepSmoke(now.Add(-time.Minute))
		synctest.Wait()

		if d.tierSweepRunning.Load() {
			t.Error("tierSweepRunning is still true after the smoke panicked")
		}
		recs := d.heartbeatPanics.since(now.Add(-time.Hour))
		if len(recs) != 1 || recs[0].step != "patrol:tier_sweep_smoke" || recs[0].value != "smoke boom" {
			t.Errorf("heartbeat panics = %+v, want one patrol:tier_sweep_smoke record for the smoke panic", recs)
		}
	})
}

// newSweepSmokeRetryDaemon is a temp-town daemon whose launch seam steps through results, repeating the last.
func newSweepSmokeRetryDaemon(t *testing.T, now time.Time, results ...tierSweepLaunch) (*Daemon, *clockwork.FakeClock, *int) {
	t.Helper()
	d, _, _, _ := newTierSweepDaemon(t, now, "gastown")
	d.patrolConfig.Patrols.TierSweep.Runner = runnerTestConfig(t)
	d.tierSweepSeams.localMainSHA = func(string) (string, error) { return runnerTestSHA, nil }
	launches := 0
	d.tierSweepSeams.launch = func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch {
		l := results[min(launches, len(results)-1)]
		launches++
		return l
	}
	return d, d.clk().(*clockwork.FakeClock), &launches
}

// readSweepSmokeRecord decodes the launch-smoke record from the daemon's town.
func readSweepSmokeRecord(t *testing.T, d *Daemon) sweepSmokeRecord {
	t.Helper()
	data, err := os.ReadFile(sweepSmokeRecordPath(d.config.TownRoot))
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	var got sweepSmokeRecord
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode record %s: %v", data, err)
	}
	return got
}

// TestSweepSmokeDeclinedRetries pins retry steps, the 3-minute window and first-attempt failures.
func TestSweepSmokeDeclinedRetries(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	start := now.Add(-time.Minute)
	declined := tierSweepLaunch{exitCode: -1, declined: true}
	for _, tc := range []struct {
		name     string
		results  []tierSweepLaunch
		launches int
		elapsed  time.Duration
		want     sweepSmokeRecord
	}{
		{"declined then started", []tierSweepLaunch{declined, {exitCode: 0}}, 2, 15 * time.Second,
			sweepSmokeRecord{Time: now.Add(15 * time.Second), DaemonStart: start, Outcome: "started"}},
		{"declined throughout", []tierSweepLaunch{declined}, 12, 3 * time.Minute,
			sweepSmokeRecord{Time: now.Add(165 * time.Second), DaemonStart: start, Outcome: "declined"}},
		{"failed first", []tierSweepLaunch{{exitCode: -1, err: errors.New("killed\nmore")}}, 1, 0,
			sweepSmokeRecord{Time: now, DaemonStart: start, Outcome: "failed", Detail: "killed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, clk, launches := newSweepSmokeRetryDaemon(t, now, tc.results...)
			runOnClock(t, clk, 15*time.Second, func() {
				d.recordSweepSmokeAtStart(context.Background(), start)
			})
			got := readSweepSmokeRecord(t, d)
			if !got.Time.Equal(tc.want.Time) || !got.DaemonStart.Equal(tc.want.DaemonStart) ||
				got.Outcome != tc.want.Outcome || got.Detail != tc.want.Detail {
				t.Errorf("record = %+v, want %+v", got, tc.want)
			}
			if *launches != tc.launches || clk.Now().Sub(now) != tc.elapsed {
				t.Errorf("launches = %d, clock advanced %s; want %d and %s", *launches, clk.Now().Sub(now), tc.launches, tc.elapsed)
			}
		})
	}
}

// TestSweepSmokeDeclinedRetryStopsOnContextEnd: an ended context records declined and launches no more.
func TestSweepSmokeDeclinedRetryStopsOnContextEnd(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, clk, launches := newSweepSmokeRetryDaemon(t, now, tierSweepLaunch{exitCode: -1, declined: true})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.recordSweepSmokeAtStart(ctx, now.Add(-time.Minute))
	}()
	// The declined launch must be waiting on the clock before the context ends;
	// a smoke that returned at once has nothing to cancel.
	waitCtx, stop := context.WithTimeout(context.Background(), signalWait)
	defer stop()
	if err := clk.BlockUntilContext(waitCtx, 1); err != nil {
		cancel()
		within(t, signalWait, "the smoke after the missing clock wait", done)
		t.Fatalf("the declined launch did not wait on the daemon's clock: %v", err)
	}
	cancel()
	within(t, signalWait, "the record after the context ended", done)
	if *launches != 1 {
		t.Errorf("launches = %d, want 1: an ended context launches no more", *launches)
	}
	if got := readSweepSmokeRecord(t, d); got.Outcome != "declined" || !got.Time.Equal(now) {
		t.Errorf("record = %+v, want declined at %v", got, now)
	}
}
