package cmd

import (
	"encoding/json"
	"testing"
	"time"
)

// TestDashboardTrendRollingCounts: landed_24h and rejected_24h count the landings
// and rejections of the 24 hours up to now, whatever clock hour they fall in.
// now is 00:15 UTC, so the buckets start 23h15m back: a record 23h30m back counts
// outside them, 24h1m back does not, and one after now does not.
func TestDashboardTrendRollingCounts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 15, 0, 0, time.UTC)
	back := func(d time.Duration) []time.Time { return []time.Time{now.Add(-d)} }
	cases := []struct {
		name                     string
		landings, rejections     []time.Time
		wantLanded, wantRejected int
	}{
		{"23h30m back counts outside the buckets", back(23*time.Hour + 30*time.Minute), back(23*time.Hour + 30*time.Minute), 1, 1},
		{"24h1m back does not count", back(24*time.Hour + time.Minute), back(24*time.Hour + time.Minute), 0, 0},
		{"after now does not count", []time.Time{now.Add(time.Minute)}, []time.Time{now.Add(time.Minute)}, 0, 0},
		{"empty window carries both fields as zero", nil, nil, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var recs []omRecord
			for _, at := range tc.landings {
				recs = append(recs, omTestRec("gt-roll", "approve", 0.9, "daemon", at))
			}
			var rejs []omRejection
			for _, at := range tc.rejections {
				rejs = append(rejs, omRejection{At: at, Bead: "gt-roll", Kind: "review"})
			}
			raw, err := json.Marshal(buildTrendIn(now, recs, nil, rejs, nil, time.UTC))
			if err != nil {
				t.Fatalf("encode trend: %v", err)
			}
			var feed map[string]any
			if err := json.Unmarshal(raw, &feed); err != nil {
				t.Fatalf("decode trend: %v", err)
			}
			for key, want := range map[string]int{"landed_24h": tc.wantLanded, "rejected_24h": tc.wantRejected} {
				if got, ok := feed[key]; !ok || got != float64(want) {
					t.Errorf("%s = %v (present %t), want %d", key, got, ok, want)
				}
			}
		})
	}
}
