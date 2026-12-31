package daemon

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
)

// freshWireSHA is the commit a full red record judged.
const freshWireSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// freshWireDaemon sweeps tip over a town whose full red record names recorded
// and whose patrol clock is one second newer, so the run is the cadence re-run,
// not a deferred retry.
func freshWireDaemon(t *testing.T, now time.Time, tip, recorded string) (*Daemon, *tierSweepRunRecorder, func() string) {
	t.Helper()
	d, rec, _, logs := newTierSweepDaemon(t, now, "gastown")
	d.tierSweepSeams.mainSHA = func(context.Context, string) (string, error) { return tip, nil }
	d.tierSweepSeams.worktree = func(context.Context, string, string, string) (func(), error) { return func() {}, nil }
	state := tierSweepState{LastRun: now.Add(-time.Hour), LastSHA: recorded, LastGreenSHA: "green0", RedCycles: 3,
		Tiers: map[string]tierSweepTierResult{
			"integration": {Verdict: tierSweepRed, Failed: 1, FailedNames: []string{"TestRed"}, SHA: recorded},
		}}
	if err := writeTierSweepState(d.config.TownRoot, "gastown", state); err != nil {
		t.Fatal(err)
	}
	if err := savePatrolLastRun(d.config.TownRoot, "tier_sweep", now.Add(-time.Hour).Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	return d, rec, logs.String
}

// freshWireRun runs one cycle, checks the stage copy carries want, and checks
// the cycle logs line once.
func freshWireRun(t *testing.T, d *Daemon, rec *tierSweepRunRecorder, want time.Time, line string, logText func() string) {
	t.Helper()
	if !d.runTierSweep() {
		t.Fatal("runTierSweep deferred; want a verdict")
	}
	if len(rec.stages) != 1 {
		t.Fatalf("stages = %+v, want the integration and race stage", rec.stages)
	}
	for _, st := range rec.stages {
		if !st.freshAfter.Equal(want) {
			t.Errorf("%s stage freshAfter = %v, want %v", st.step, st.freshAfter, want)
		}
	}
	if got := strings.Count(logText(), line); got != 1 {
		t.Errorf("log has %d %q lines, want one; got:\n%s", got, line, logText())
	}
}

// freshWireLine is the one line each cycle logs for the wire.
func freshWireLine(fresh string, reuse bool) string {
	return "tier_sweep: gastown: " + freshWireSHA[:12] + " fresh_after=" + fresh + " reuse_finished_result=" + strconv.FormatBool(reuse)
}

// A cycle at a tip whose full red record judged hands every stage its LastRun.
func TestTierSweepFreshWireSetsFreshAfter(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, rec, logText := freshWireDaemon(t, now, freshWireSHA, freshWireSHA)
	freshWireRun(t, d, rec, now.Add(-time.Hour), freshWireLine(now.Add(-time.Hour).Format(time.RFC3339), false), logText)
}

// A new tip, and the key true, each hand every stage a zero freshAfter.
func TestTierSweepFreshWireZeroCases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		reuse    bool
		recorded string
	}{
		{"row 1: a new tip", false, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
		{"row 2: the key true at the judged tip", true, freshWireSHA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := atHour(time.Now(), 15)
			d, rec, logText := freshWireDaemon(t, now, freshWireSHA, tc.recorded)
			d.patrolConfig.Patrols.TierSweep.ReuseFinishedResult = tc.reuse
			freshWireRun(t, d, rec, time.Time{}, freshWireLine("none", tc.reuse), logText)
		})
	}
}

// The fresh red verdict adds one RedCycle and leaves the tip red in the record.
func TestTierSweepFreshWireRedCounts(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	lastRun := now.Add(-time.Hour)
	d, rec, logText := freshWireDaemon(t, now, freshWireSHA, freshWireSHA)
	rec.result = func(st tierSweepStage) tierSweepStageResult {
		if !st.freshAfter.Equal(lastRun) {
			t.Errorf("%s stage freshAfter = %v, want the record's LastRun %v", st.step, st.freshAfter, lastRun)
		}
		var b strings.Builder
		for _, tier := range st.tiers {
			b.WriteString("tier-sweep: " + tier + " RED passed=0 failed=1 skipped=0 failed: ./internal/x (logs /scratch/tier-sweep.x)\n")
		}
		return tierSweepStageResult{output: b.String(), exitCode: 1, ran: true}
	}
	freshWireRun(t, d, rec, lastRun, freshWireLine(lastRun.Format(time.RFC3339), false), logText)
	got := tierSweepTestState(t, d, "gastown")
	if got.LastSHA != freshWireSHA || got.Tiers["integration"].Verdict != tierSweepRed || got.LastGreenSHA != "green0" {
		t.Errorf("record = %+v, want the tip %s still red with no green", got, freshWireSHA)
	}
	if got.RedCycles != 4 {
		t.Errorf("RedCycles = %d, want 4: one fresh red cycle adds one", got.RedCycles)
	}
}
