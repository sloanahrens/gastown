package daemon

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestTierSweepStagesHoldNoShellTier: the retired shell tier is no stage of a
// cycle, and the integration and race tiers are the whole schedule.
func TestTierSweepStagesHoldNoShellTier(t *testing.T) {
	t.Parallel()
	stages := tierSweepStages("gastown")
	if len(stages) == 0 {
		t.Fatal("a cycle planned no stage")
	}
	var tiers []string
	for _, st := range stages {
		if slices.Contains(st.tiers, "shell") {
			t.Errorf("stage tiers = %v, want no shell tier", st.tiers)
		}
		tiers = append(tiers, st.tiers...)
	}
	if want := []string{"integration", "race"}; !slices.Equal(tiers, want) {
		t.Errorf("cycle tiers = %v, want %v", tiers, want)
	}
}

// TestTierSweepNoShellVerdictDecidesGreen: only the integration and race
// verdicts decide whether a cycle is green. A shell line, red or absent, is
// neither a stage tier nor recorded, and the swept line names no shell result.
func TestTierSweepNoShellVerdictDecidesGreen(t *testing.T) {
	t.Parallel()
	const (
		greenIntegration = "tier-sweep: integration GREEN passed=4 failed=0 skipped=0 (logs /tmp/tier-sweep.x)\n"
		redIntegration   = "tier-sweep: integration RED passed=3 failed=1 skipped=0 failed: ./internal/cmd (logs /tmp/tier-sweep.x)\n"
		greenRace        = "tier-sweep: race GREEN passed=2 failed=0 skipped=0 (logs /tmp/tier-sweep.y)\n"
		redRace          = "tier-sweep: race RED passed=1 failed=1 skipped=0 failed: ./internal/race (logs /tmp/tier-sweep.y)\n"
		redShell         = "tier-sweep: shell RED passed=1 failed=1 skipped=0 failed: scripts/x.sh (logs /tmp/tier-sweep.z)\n"
	)
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tests := []struct {
		name      string
		output    string
		exitCode  int
		wantGreen bool
		wantSwept string
	}{
		{
			name:      "a green integration and race run is a green cycle with no shell verdict",
			output:    greenIntegration + greenRace,
			exitCode:  0,
			wantGreen: true,
			wantSwept: "tier_sweep: gastown: swept aaaaaaaa (integration GREEN, race GREEN)",
		},
		{
			name:      "a red shell line does not decide the cycle",
			output:    redShell + greenIntegration + greenRace,
			exitCode:  tierSweepRedExit,
			wantGreen: true,
			wantSwept: "tier_sweep: gastown: swept aaaaaaaa (integration GREEN, race GREEN)",
		},
		{
			name:      "a red race decides the cycle",
			output:    greenIntegration + redRace,
			exitCode:  tierSweepRedExit,
			wantGreen: false,
			wantSwept: "tier_sweep: gastown: swept aaaaaaaa (integration GREEN, race RED)",
		},
		{
			name:      "a red integration decides the cycle",
			output:    redIntegration + greenRace,
			exitCode:  tierSweepRedExit,
			wantGreen: false,
			wantSwept: "tier_sweep: gastown: swept aaaaaaaa (integration RED, race GREEN)",
		},
		{
			name:      "a missing race verdict decides the cycle",
			output:    greenIntegration,
			exitCode:  0,
			wantGreen: false,
			wantSwept: "tier_sweep: gastown: swept aaaaaaaa (integration GREEN, race RED)",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := atHour(time.Now(), 15)
			d, rec, _, logs := newTierSweepDaemon(t, now, "gastown")
			rec.result = func(tierSweepStage) tierSweepStageResult {
				return tierSweepStageResult{output: tc.output, exitCode: tc.exitCode, ran: true}
			}
			d.tierSweepSeams.mainSHA = func(context.Context, string) (string, error) { return sha, nil }
			d.tierSweepSeams.worktree = func(context.Context, string, string, string) (func(), error) { return func() {}, nil }

			if !d.runTierSweep() {
				t.Fatal("runTierSweep deferred; want a verdict")
			}
			st := tierSweepTestState(t, d, "gastown")
			if st.LastSHA != sha {
				t.Errorf("LastSHA = %q, want %s", st.LastSHA, sha)
			}
			wantGreenSHA := ""
			if tc.wantGreen {
				wantGreenSHA = sha
			}
			if st.LastGreenSHA != wantGreenSHA {
				t.Errorf("LastGreenSHA = %q, want %q", st.LastGreenSHA, wantGreenSHA)
			}
			if _, ok := st.Tiers["shell"]; ok {
				t.Errorf("tiers = %+v, want no shell result", st.Tiers)
			}
			for _, tier := range []string{"integration", "race"} {
				if _, ok := st.Tiers[tier]; !ok {
					t.Errorf("tiers = %+v, want %s judged", st.Tiers, tier)
				}
			}
			raw, err := os.ReadFile(tierSweepStatePath(d.config.TownRoot, "gastown"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), `"shell"`) {
				t.Errorf("record names a shell result: %s", raw)
			}
			out := logs.String()
			if !strings.Contains(out, tc.wantSwept) {
				t.Errorf("log missing swept line %q; got:\n%s", tc.wantSwept, out)
			}
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(line, "tier_sweep: gastown: swept ") && strings.Contains(line, "shell") {
					t.Errorf("swept line names a shell result: %s", line)
				}
			}
		})
	}
}
