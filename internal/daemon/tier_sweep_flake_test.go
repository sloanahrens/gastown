package daemon

import (
	"bytes"
	"log"
	"maps"
	"reflect"
	"slices"
	"testing"
)

func TestTierSweepMarkFlakes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		prior   tierSweepState
		results map[string]tierSweepTierResult
		want    []string
	}{
		{"RED then GREEN at the same sha", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: "new"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, []string{"race"}},
		{"RED at another sha", tierSweepState{LastSHA: "old", Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: "old"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, nil},
		{"prior GREEN", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen, SHA: "new"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, nil},
		{"RED carried forward from an earlier sha", tierSweepState{LastSHA: "new", Partial: true, Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: "old"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, nil},
		{"Partial prior record whose tier SHA is sha", tierSweepState{LastSHA: "new", Partial: true, Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: "new"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, []string{"race"}},
		{"tier missing from the prior record", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"lint": {Verdict: tierSweepRed, SHA: "new"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, nil},
		{"RED now", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: "new"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed}}, nil},
		{"two tiers sorted", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: "new"}, "lint": {Verdict: tierSweepRed, SHA: "new"}, "unit": {Verdict: tierSweepRed, SHA: "new"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}, "lint": {Verdict: tierSweepGreen}, "unit": {Verdict: tierSweepRed}}, []string{"lint", "race"}},
	}
	for _, tc := range tests {
		before := maps.Clone(tc.results)
		if got := tierSweepMarkFlakes(tc.prior, "new", tc.results); !slices.Equal(got, tc.want) {
			t.Errorf("%s: flaked = %v, want %v", tc.name, got, tc.want)
		}
		if !reflect.DeepEqual(tc.results, before) {
			t.Errorf("%s: results changed to %v", tc.name, tc.results)
		}
	}
}

func TestTierSweepNoteFlakes(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123"
	prior := tierSweepState{LastSHA: sha, Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: sha}, "lint": {Verdict: tierSweepRed, SHA: sha}}}
	tests := []struct {
		name    string
		results map[string]tierSweepTierResult
		want    []string
		logs    string
	}{
		{"one flaked tier logs one line", map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, []string{"race"}, "tier_sweep: gastown: race flaked at 0123456789ab: RED then GREEN on the same commit\n"},
		{"a tier that did not flake logs nothing", map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed}}, nil, ""},
		{"two flaked tiers log two lines", map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}, "lint": {Verdict: tierSweepGreen}}, []string{"lint", "race"},
			"tier_sweep: gastown: lint flaked at 0123456789ab: RED then GREEN on the same commit\n" +
				"tier_sweep: gastown: race flaked at 0123456789ab: RED then GREEN on the same commit\n"},
	}
	for _, tc := range tests {
		var logs bytes.Buffer
		d := &Daemon{logger: log.New(&logs, "", 0)}
		if got := d.tierSweepNoteFlakes("gastown", sha, prior, tc.results); !slices.Equal(got, tc.want) {
			t.Errorf("%s: flaked = %v, want %v", tc.name, got, tc.want)
		}
		if logs.String() != tc.logs {
			t.Errorf("%s: log = %q, want %q", tc.name, logs.String(), tc.logs)
		}
	}
}
