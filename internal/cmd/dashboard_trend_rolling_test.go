package cmd

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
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

// TestLandingRollingSeries: landing_rolling carries one point per hour boundary
// strictly before now truncated to 10 minutes, from local midnight of the oldest
// of the 14 chart days, each N counting the trailing 24 hours with InWindow,
// then one final point for now truncated to 10 minutes whose N equals Landed24h.
// Every row's At values are strictly increasing.
func TestLandingRollingSeries(t *testing.T) {
	t.Parallel()
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("load America/Chicago: %v", err)
	}
	zone := time.FixedZone("test", -5*60*60)
	rec := func(at time.Time) omRecord { return omTestRec("gt-y", "approve", 0.9, "daemon", at) }
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, zone)
	late := time.Date(2026, 11, 23, 12, 34, 0, 0, zone)
	justAfter := time.Date(2026, 11, 23, 12, 3, 0, 0, zone)
	firstDay := func(h int) time.Time { return time.Date(2026, 11, 10, h, 0, 0, 0, zone) }
	type wantPoint struct {
		at time.Time
		n  int
	}
	tests := []struct {
		name  string
		recs  []omRecord
		now   time.Time
		loc   *time.Location
		want  []wantPoint
		last  int
		zero  bool
		check func(t *testing.T, got []dashboard.RollingPoint)
	}{
		{name: "empty record list is all zeros", now: now, loc: zone, zero: true},
		{name: "landing exactly on a boundary", recs: []omRecord{rec(now.Add(-2 * time.Hour))}, now: now, loc: zone,
			want: []wantPoint{{now.Add(-26 * time.Hour), 0}, {now.Add(-2 * time.Hour), 1}, {now.Add(-time.Hour), 1}}, last: 1},
		{name: "landing exactly 24 hours before a point", recs: []omRecord{rec(now.Add(-26 * time.Hour))}, now: now, loc: zone,
			want: []wantPoint{{now.Add(-26 * time.Hour), 1}, {now.Add(-3 * time.Hour), 1}, {now.Add(-2 * time.Hour), 0}}},
		{name: "landing after now is in no point", recs: []omRecord{rec(now.Add(time.Minute))}, now: now, loc: zone, zero: true},
		{name: "day before the oldest chart day counts in the first points",
			recs: []omRecord{rec(time.Date(2026, 11, 9, 23, 0, 0, 0, zone)), rec(time.Date(2026, 11, 8, 23, 0, 0, 0, zone))},
			now:  now, loc: zone,
			want: []wantPoint{{firstDay(0), 1}, {firstDay(1), 1}, {firstDay(23), 0}}},
		{name: "25 hour day in America/Chicago", now: time.Date(2026, 11, 2, 12, 0, 0, 0, chicago), loc: chicago, zero: true,
			check: func(t *testing.T, got []dashboard.RollingPoint) {
				start := time.Date(2026, 11, 1, 0, 0, 0, 0, chicago)
				n := 0
				for _, p := range got {
					if p.Day == "2026-11-01" {
						n++
						if want := float64(p.At.Sub(start)) / float64(25*time.Hour); math.Abs(p.Frac-want) > 1e-9 {
							t.Errorf("point %v Frac = %v, want %v", p.At, p.Frac, want)
						}
					}
				}
				if n != 25 {
					t.Errorf("points on 2026-11-01 = %d, want 25", n)
				}
			}},
		{name: "last point equals Landed24h", recs: []omRecord{rec(late.Add(-23 * time.Hour)), rec(late.Add(-24 * time.Hour)), rec(late.Add(-30 * time.Hour))},
			now: late, loc: zone, last: 1},
		{name: "now at 12:03 ends with one 12:00 point", recs: []omRecord{rec(time.Date(2026, 11, 23, 12, 1, 0, 0, zone))},
			now: justAfter, loc: zone,
			want: []wantPoint{{now.Add(-time.Hour), 0}, {now, 1}}, last: 1},
		{name: "now exactly 12:00 ends with one 12:00 point", recs: []omRecord{rec(now)},
			now: now, loc: zone,
			want: []wantPoint{{now.Add(-time.Hour), 0}, {now, 1}}, last: 1},
	}
	if b, err := json.Marshal(buildTrendIn(now, nil, nil, nil, nil, zone)); err != nil || !strings.Contains(string(b), `"landing_rolling":[`) {
		t.Errorf("empty trend JSON has no landing_rolling list (err %v)", err)
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tr := buildTrendIn(tc.now, tc.recs, nil, nil, nil, tc.loc)
			got := tr.LandingRolling
			if len(got) == 0 {
				t.Fatal("LandingRolling is empty, want the series")
			}
			last := got[len(got)-1]
			if last.N != tc.last || last.N != tr.Landed24h {
				t.Errorf("last point N = %d, want %d and Landed24h %d", last.N, tc.last, tr.Landed24h)
			}
			if want := tc.now.Truncate(10 * time.Minute); !last.At.Equal(want) {
				t.Errorf("last point At = %v, want %v", last.At, want)
			}
			for i := 1; i < len(got); i++ {
				if !got[i-1].At.Before(got[i].At) {
					t.Errorf("point %d At = %v is not after previous At = %v", i, got[i].At, got[i-1].At)
				}
			}
			for _, p := range got {
				if tc.zero && p.N != 0 {
					t.Errorf("point %v N = %d, want 0", p.At, p.N)
				}
			}
			for _, w := range tc.want {
				found := false
				for _, p := range got {
					if p.At.Equal(w.at) {
						found = true
						if p.N != w.n {
							t.Errorf("point %v N = %d, want %d", w.at, p.N, w.n)
						}
					}
				}
				if !found {
					t.Errorf("point %v missing", w.at)
				}
			}
			if tc.check != nil {
				tc.check(t, got)
			}
		})
	}
}
