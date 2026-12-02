package daemon

import (
	"testing"
	"time"
)

func TestTierSweepResultStale(t *testing.T) {
	t.Parallel()
	freshAfter := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		finished   time.Time
		freshAfter time.Time
		want       bool
	}{
		{"row 1: zero freshAfter adopts a result that names no finish time", time.Time{}, time.Time{}, false},
		{"row 2: a result finished before freshAfter is stale", freshAfter.Add(-time.Minute), freshAfter, true},
		{"row 3: a result finished exactly at freshAfter is stale", freshAfter, freshAfter, true},
		{"row 4: a result finished after freshAfter is not stale", freshAfter.Add(time.Minute), freshAfter, false},
		{"row 5: a zero finish time is stale under a set freshAfter", time.Time{}, freshAfter, true},
		{"row 6: zero freshAfter adopts a result finished before any cutoff", freshAfter.Add(-time.Minute), time.Time{}, false},
	}
	for _, tc := range tests {
		if got := tierSweepResultStale(tc.finished, tc.freshAfter); got != tc.want {
			t.Errorf("%s: tierSweepResultStale = %t, want %t", tc.name, got, tc.want)
		}
	}
}
