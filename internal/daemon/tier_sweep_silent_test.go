package daemon

import (
	"context"
	"maps"
	"testing"
	"time"
)

// TestTierSweepAbortedRecordMovesOnlyTheStarvedCount runs the helper that a
// cycle with no verdict writes: a tier cut off before it printed counts up, and
// nothing else in the record moves.
func TestTierSweepAbortedRecordMovesOnlyTheStarvedCount(t *testing.T) {
	t.Parallel()
	stages := tierSweepStages("gastown")
	both := map[string]bool{"integration": true, "race": true}
	tests := []struct {
		name    string
		prior   map[string]int
		starved map[string]bool
		wantOK  bool
		want    map[string]int
	}{
		{"both tiers starved from zero", nil, both, true, map[string]int{"integration": 1, "race": 1}},
		{"both tiers starved from two", map[string]int{"integration": 2, "race": 2}, both, true, map[string]int{"integration": 3, "race": 3}},
		{"no tier starved does not write", map[string]int{"integration": 2}, nil, false, map[string]int{"integration": 2}},
	}
	for _, tc := range tests {
		state := tierSweepState{LastSHA: "tips0", LastRun: time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC), Starved: tc.prior}
		got, ok := tierSweepAbortedRecord(state, tc.starved, stages)
		if ok != tc.wantOK {
			t.Errorf("%s: write = %t, want %t", tc.name, ok, tc.wantOK)
		}
		if !maps.Equal(got.Starved, tc.want) {
			t.Errorf("%s: Starved = %v, want %v", tc.name, got.Starved, tc.want)
		}
		if got.LastSHA != state.LastSHA || !got.LastRun.Equal(state.LastRun) {
			t.Errorf("%s: LastSHA %q, LastRun %v; want %q, %v: a silent cycle moves neither",
				tc.name, got.LastSHA, got.LastRun, state.LastSHA, state.LastRun)
		}
	}
}

// TestTierSweepSilentStageStarvesItsTiersToTheAlert runs three cycles in which
// the one stage prints no verdict. The starved count of both tiers reaches the
// attention threshold while the record keeps its tip and last run.
func TestTierSweepSilentStageStarvesItsTiersToTheAlert(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, rec, _, _ := newTierSweepDaemon(t, now, "gastown")
	rec.result = func(tierSweepStage) tierSweepStageResult {
		return tierSweepStageResult{exitCode: -1, timedOut: true, ran: true}
	}
	d.tierSweepSeams.mainSHA = func(context.Context, string) (string, error) { return "tips1", nil }
	d.tierSweepSeams.worktree = func(context.Context, string, string, string) (func(), error) { return func() {}, nil }
	for i := 1; i <= tierSweepStarvedAlertAfter; i++ {
		cycle := d.startDogCycle("tier_sweep")
		if d.runTierSweepRig(context.Background(), cycle, "gastown", now) {
			t.Fatalf("cycle %d returned true; a cycle with no verdict defers", i)
		}
		cycle.close()
	}
	st := tierSweepTestState(t, d, "gastown")
	for _, tier := range []string{"integration", "race"} {
		if got := st.Starved[tier]; got != tierSweepStarvedAlertAfter {
			t.Errorf("Starved[%s] = %d after %d silent cycles, want %d", tier, got, tierSweepStarvedAlertAfter, tierSweepStarvedAlertAfter)
		}
	}
	if st.LastSHA != "" {
		t.Errorf("LastSHA = %q, want \"\": a silent cycle records no tip", st.LastSHA)
	}
	if !st.LastRun.IsZero() {
		t.Errorf("LastRun = %v, want zero: a silent cycle records no run", st.LastRun)
	}
}
