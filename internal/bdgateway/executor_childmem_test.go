package bdgateway

import (
	"context"
	"testing"
)

// TestExecutorChildMemStats: the window reports peak, sum and count of the bd
// children that reported a MaxRSSKB (no reading counts in none), then zeros,
// then a later call's own stats.
func TestExecutorChildMemStats(t *testing.T) {
	t.Parallel()
	p100, p300, p50 := newExitedFake(0, "", ""), newExitedFake(0, "", ""), newExitedFake(0, "", "")
	p100.maxRSS, p100.maxRSSKnown = 100, true
	p300.maxRSS, p300.maxRSSKnown = 300, true
	p50.maxRSS, p50.maxRSSKnown = 50, true
	runner := &fakeRunner{queue: []Process{p100, p300, newExitedFake(0, "", ""), p50}}
	e := newTestExecutor(t, testWorkspace(t), runner)
	// Each row: calls to run, then the window read want (peak, sum, calls).
	for _, s := range [][4]uint64{{3, 300, 400, 2}, {0, 0, 0, 0}, {1, 50, 50, 1}} {
		for n := uint64(0); n < s[0]; n++ {
			if err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, &resultFrames{}); err != nil {
				t.Fatalf("Exec: %v", err)
			}
		}
		if peak, sum, calls := e.TakeChildMemStats(); peak != s[1] || sum != s[2] || calls != s[3] {
			t.Errorf("after %d call(s): (peak, sum, calls) = (%d, %d, %d), want (%d, %d, %d)", s[0], peak, sum, calls, s[1], s[2], s[3])
		}
	}
}

// TestTakeChildMemStatsZeroExecutor: a zero-value executor answers zeros.
func TestTakeChildMemStatsZeroExecutor(t *testing.T) {
	t.Parallel()
	var typedNil *Executor
	for _, e := range []*Executor{nil, typedNil, {}} {
		if peak, sum, calls := e.TakeChildMemStats(); peak != 0 || sum != 0 || calls != 0 {
			t.Errorf("TakeChildMemStats = (%d, %d, %d), want zeros", peak, sum, calls)
		}
	}
}
