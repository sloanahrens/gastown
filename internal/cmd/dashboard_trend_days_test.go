package cmd

import (
	"testing"
	"time"

	_ "time/tzdata" // the fall-back row loads America/Chicago, so it must not depend on the host's zoneinfo

	"github.com/steveyegge/gastown/internal/landings"
)

// TestDashboardTrendLandingDays: landingDays folds the landings of every rig
// into the 14 local calendar days ending with now's local day, oldest first. A
// day with no landing is present with zero, a landing 14 days back or after now
// is in no day, a UTC-stamped landing counts in its local day, and the window
// across the America/Chicago fall-back on 2026-11-01 still has 14 consecutive
// dates, with both of that day's repeated hours counted in it (gt-1vmtc9).
func TestDashboardTrendLandingDays(t *testing.T) {
	t.Parallel()
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("load America/Chicago: %v", err)
	}
	zone := time.FixedZone("test", -5*60*60)
	at := func(rig string, when time.Time) omRecord {
		return omRecord{Record: landings.Record{Rig: rig, LandedAt: when}}
	}
	tests := []struct {
		name string
		recs []omRecord
		now  time.Time
		loc  *time.Location
		want map[string]int // landed per local day; a day not named landed 0
	}{
		{
			name: "window edges and every rig",
			recs: []omRecord{
				at("gastown", time.Date(2026, 11, 9, 23, 0, 0, 0, zone)),  // 14 days back: in no day
				at("gastown", time.Date(2026, 11, 10, 9, 0, 0, 0, zone)),  // oldest day
				at("beads", time.Date(2026, 11, 10, 17, 0, 0, 0, zone)),   // oldest day, another rig
				at("gastown", time.Date(2026, 11, 23, 8, 0, 0, 0, zone)),  // today
				at("gastown", time.Date(2026, 11, 23, 13, 0, 0, 0, zone)), // after now: in no day
			},
			now:  time.Date(2026, 11, 23, 12, 0, 0, 0, zone),
			loc:  zone,
			want: map[string]int{"2026-11-10": 2, "2026-11-23": 1},
		},
		{
			name: "UTC stamp counts in its local day",
			recs: []omRecord{
				at("gastown", time.Date(2026, 11, 22, 6, 5, 0, 0, time.UTC)),  // 00:05 CST on 11-22
				at("gastown", time.Date(2026, 11, 22, 5, 59, 0, 0, time.UTC)), // 23:59 CST on 11-21
			},
			now:  time.Date(2026, 11, 22, 12, 0, 0, 0, chicago),
			loc:  chicago,
			want: map[string]int{"2026-11-21": 1, "2026-11-22": 1},
		},
		{
			name: "fall-back window has 14 consecutive dates",
			recs: []omRecord{
				at("gastown", time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC)),  // 01:30 CDT on 11-01
				at("gastown", time.Date(2026, 11, 1, 7, 30, 0, 0, time.UTC)),  // 01:30 CST on 11-01
				at("gastown", time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)), // 14 days back: in no day
			},
			now:  time.Date(2026, 11, 10, 12, 0, 0, 0, chicago),
			loc:  chicago,
			want: map[string]int{"2026-11-01": 2},
		},
		{
			name: "no records",
			now:  time.Date(2026, 11, 23, 12, 0, 0, 0, zone),
			loc:  zone,
			want: map[string]int{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := landingDays(tc.recs, tc.now, tc.loc)
			if len(got) != 14 {
				t.Fatalf("landing days = %d, want 14", len(got))
			}
			y, m, d := tc.now.In(tc.loc).Date()
			for i, day := range got {
				wantDay := time.Date(y, m, d-(13-i), 12, 0, 0, 0, time.UTC).Format("2006-01-02")
				if day.Day != wantDay {
					t.Fatalf("day %d = %q, want %q: the days are consecutive calendar dates, oldest first, ending with now's local day", i, day.Day, wantDay)
				}
				if day.Landed != tc.want[day.Day] {
					t.Errorf("%s landed = %d, want %d", day.Day, day.Landed, tc.want[day.Day])
				}
			}
		})
	}
}
