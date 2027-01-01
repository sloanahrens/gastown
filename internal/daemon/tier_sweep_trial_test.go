package daemon

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

var (
	trialFailedLine = tiersweep.TrialResultLine(42, 1048576, 12, 2, []string{"./internal/a", "./internal/b"})
	trialPassedLine = tiersweep.TrialResultLine(3, 9, 4, 0, nil)
)

// TestTierSweepTrialResult pins what the race trial's result line reads as.
func TestTierSweepTrialResult(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, note, names string
		failed            int
		ok                bool
	}{
		{"a line with failures names its packages", trialFailedLine, "./internal/a ./internal/b", 2, true},
		{"failed=0 is a result with no failed package", trialPassedLine, "", 0, true},
		{"the not due line is not a result", "tier-sweep: race: integration-tagged trial: not due, last run 2027-01-01T05:00:00Z", "", 0, false},
		{"a stamp warning is not a result", "tier-sweep: race: integration-tagged trial: read stamp /state/trial.stamp: no such file", "", 0, false},
		{"another note joined before and after is skipped", "warnings: build gt: skipped; " + trialFailedLine + "; skipped \"slow\": 2 test(s)", "./internal/a ./internal/b", 2, true},
		{"a count too large for an int still alerts", "tier-sweep: race: integration-tagged trial: 1s, peak memory 1 bytes, passed=1 failed=99999999999999999999999 failed: ./a", "./a", math.MaxInt, true},
		{"an empty note holds no result", "", "", 0, false},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			failed, names, ok := tierSweepTrialResult(r.note)
			if failed != r.failed || names != r.names || ok != r.ok {
				t.Fatalf("tierSweepTrialResult(%q) = (%d, %q, %v), want (%d, %q, %v)", r.note, failed, names, ok, r.failed, r.names, r.ok)
			}
		})
	}
}

// TestTierSweepTrialAlert: a failed trial raises one escalation, a later clean
// trial clears it, and a race tier with no result line, or a trial line on
// another tier, raises and clears nothing.
func TestTierSweepTrialAlert(t *testing.T) {
	t.Parallel()
	d, _, _, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	notes := notifyfake.New()
	d.notifier = notes
	spec := sweeprunner.Spec{Rig: "gastown", SHA: runnerTestSHA, OutDir: "/state/sweep/gastown"}
	const key = "race-trial-failed:gastown"
	result := func(tier, note string) sweeprunner.Result {
		return sweeprunner.Result{Tiers: []sweeprunner.Tier{{Tier: "integration", Note: "other"}, {Tier: tier, Note: note}}}
	}

	d.tierSweepTrialAlert(spec, result("race", trialFailedLine))
	got := notes.Escalations()
	if len(got) != 1 || got[0].Escalation.Fingerprint != key {
		t.Fatalf("escalations after a failed trial = %+v, want one under %q", got, key)
	}
	if msg := got[0].Escalation.Reason; !strings.Contains(msg, "2 failed package") || !strings.Contains(msg, "./internal/a ./internal/b") || !strings.Contains(msg, spec.OutDir) || !strings.Contains(msg, "data race") {
		t.Errorf("escalation message = %q, want the count, the names, the directory and the data race note", msg)
	}

	d.tierSweepTrialAlert(spec, result("race", "not due, nothing to read"))
	d.tierSweepTrialAlert(spec, result("integration", trialFailedLine))
	if n, c := len(notes.Escalations()), len(notes.Clears()); n != 1 || c != 0 {
		t.Errorf("escalations, clears without a race result line = %d, %d; want 1, 0", n, c)
	}

	d.tierSweepTrialAlert(spec, result("race", trialPassedLine))
	if clears := notes.Clears(); len(clears) != 1 || len(clears[0].Fingerprints) != 1 || clears[0].Fingerprints[0] != key {
		t.Fatalf("clears after a clean trial = %+v, want one clear of %q", clears, key)
	}

	d.tierSweepTrialAlert(spec, result("race", tiersweep.TrialResultLine(5, 10, 3, 1, nil)))
	got = notes.Escalations()
	if len(got) != 2 || !strings.Contains(got[1].Escalation.Reason, "names not reported") {
		t.Errorf("escalations after a failed trial with no names = %+v, want the second to say names not reported", got)
	}
}

// TestTierSweepTrialStageResult: a failed trial line in the race tier's note
// raises the alert, and the alert changes neither the exit code nor the output.
// The run whose notifier refuses the alert is the same result without its effect.
func TestTierSweepTrialStageResult(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	stage := func(t *testing.T, refuse bool) (tierSweepStageResult, *notifyfake.Recorder) {
		d, spec, st, _ := runnerLauncher(t, &runnerFakeCmds{})
		notes := notifyfake.New()
		d.notifier = notes
		if refuse {
			notes.Fail(notifyfake.KindEscalate, errors.New("gt escalate: refused"))
		}
		res := runnerTestResult(spec, now)
		res.Tiers[1].Note = trialFailedLine
		staged := d.tierSweepRunnerStageResult(st, spec, res, tierSweepLaunch{exitCode: -1}, now)
		staged.output = strings.ReplaceAll(staged.output, spec.OutDir, "<out>")
		return staged, notes
	}

	alerted, alertedNotes := stage(t, false)
	refused, refusedNotes := stage(t, true)
	if got := alertedNotes.Escalations(); len(got) != 1 || got[0].Escalation.Fingerprint != "race-trial-failed:gastown" {
		t.Fatalf("escalations of the failed trial = %+v, want one under race-trial-failed:gastown", got)
	}
	if got := refusedNotes.Escalations(); len(got) != 1 || got[0].Err == nil {
		t.Fatalf("refused escalations = %+v, want the one attempt refused", got)
	}
	if alerted.exitCode != refused.exitCode || alerted.output != refused.output {
		t.Errorf("exit %d output %q with the alert; exit %d output %q without it; want both the same", alerted.exitCode, alerted.output, refused.exitCode, refused.output)
	}
	if alerted.exitCode != tierSweepRedExit || !strings.Contains(alerted.output, "sweep-run: race: "+trialFailedLine+"\n") {
		t.Errorf("exit %d, output %q; want exit %d and the race trial line in the output", alerted.exitCode, alerted.output, tierSweepRedExit)
	}
}
