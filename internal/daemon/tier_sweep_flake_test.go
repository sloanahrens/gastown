package daemon

import (
	"slices"
	"testing"
)

func TestTierSweepMarkFlakes(t *testing.T) {
	t.Parallel()
	red := tierSweepTierResult{Verdict: tierSweepRed, Failed: 1, FailedNames: []string{"TestRace"}}
	green := tierSweepTierResult{Verdict: tierSweepGreen, Passed: 3}
	verdict := func(v, sha string) tierSweepTierResult { return tierSweepTierResult{Verdict: v, SHA: sha} }
	tests := []struct {
		name    string
		prior   tierSweepState
		sha     string
		results map[string]tierSweepTierResult
		want    []string
	}{
		{"RED then GREEN at the same sha", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"race": verdict(tierSweepRed, "new")}}, "new", map[string]tierSweepTierResult{"race": green}, []string{"race"}},
		{"RED at another sha", tierSweepState{LastSHA: "old", Tiers: map[string]tierSweepTierResult{"race": verdict(tierSweepRed, "old")}}, "new", map[string]tierSweepTierResult{"race": green}, nil},
		{"prior GREEN", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"race": verdict(tierSweepGreen, "new")}}, "new", map[string]tierSweepTierResult{"race": green}, nil},
		{"RED carried forward from an earlier sha", tierSweepState{LastSHA: "new", Partial: true, Tiers: map[string]tierSweepTierResult{"race": verdict(tierSweepRed, "old")}}, "new", map[string]tierSweepTierResult{"race": green}, nil},
		{"tier missing from the prior record", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"lint": verdict(tierSweepRed, "new")}}, "new", map[string]tierSweepTierResult{"race": green}, nil},
		{"RED now", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"race": verdict(tierSweepRed, "new")}}, "new", map[string]tierSweepTierResult{"race": red}, nil},
		{"two tiers sorted", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"race": verdict(tierSweepRed, "new"), "lint": verdict(tierSweepRed, "new"), "unit": verdict(tierSweepRed, "new")}}, "new", map[string]tierSweepTierResult{"race": green, "lint": green, "unit": red}, []string{"lint", "race"}},
	}
	for _, tc := range tests {
		got := tierSweepMarkFlakes(tc.prior, tc.sha, tc.results)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: flaked = %v, want %v", tc.name, got, tc.want)
		}
		for tier, res := range tc.results {
			if res.Flaked != slices.Contains(tc.want, tier) {
				t.Errorf("%s: %s Flaked = %t, want %t", tc.name, tier, res.Flaked, !res.Flaked)
			}
		}
	}
}
