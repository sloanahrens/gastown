package cmd

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	_ "time/tzdata" // the fall-back row loads America/Chicago, so it must not depend on the host's zoneinfo

	"github.com/steveyegge/gastown/internal/dashboard"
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

// TestDashboardTrendLandingDaysWired: buildTrendIn carries landingDays on the
// trend as landing_days. Landings on two local days give the trend the same
// days landingDays folds from those records, with both counts on their days.
// A trend built from no landings still encodes landing_days as 14 zero days,
// never null and never absent (gt-suxc7b).
func TestDashboardTrendLandingDaysWired(t *testing.T) {
	t.Parallel()
	zone := time.FixedZone("test", -5*60*60)
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, zone)
	at := func(rig string, when time.Time) omRecord {
		return omRecord{Record: landings.Record{Rig: rig, LandedAt: when}}
	}
	t.Run("two days carry their counts", func(t *testing.T) {
		t.Parallel()
		recs := []omRecord{
			at("gastown", time.Date(2026, 11, 22, 9, 0, 0, 0, zone)),
			at("beads", time.Date(2026, 11, 22, 17, 0, 0, 0, zone)),
			at("gastown", time.Date(2026, 11, 23, 8, 0, 0, 0, zone)),
		}
		tr := buildTrendIn(now, recs, nil, nil, nil, zone)
		if !reflect.DeepEqual(tr.LandingDays, landingDays(recs, now, zone)) {
			t.Fatalf("landing days = %+v, want what landingDays returns %+v", tr.LandingDays, landingDays(recs, now, zone))
		}
		want := map[string]int{"2026-11-22": 2, "2026-11-23": 1}
		if len(tr.LandingDays) != 14 {
			t.Fatalf("landing days = %d, want 14", len(tr.LandingDays))
		}
		for _, day := range tr.LandingDays {
			if day.Landed != want[day.Day] {
				t.Errorf("%s landed = %d, want %d", day.Day, day.Landed, want[day.Day])
			}
		}
	})
	t.Run("no landings encodes 14 zero days", func(t *testing.T) {
		t.Parallel()
		tr := buildTrendIn(now, nil, nil, nil, nil, zone)
		raw, err := json.Marshal(tr)
		if err != nil {
			t.Fatalf("encode trend: %v", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("decode trend fields: %v", err)
		}
		encoded, ok := fields["landing_days"]
		if !ok {
			t.Fatalf("trend JSON has no landing_days field: %s", raw)
		}
		if string(encoded) == "null" {
			t.Fatalf("landing_days encodes as null, want 14 zero days: %s", raw)
		}
		var days []dashboard.LandingDay
		if err := json.Unmarshal(encoded, &days); err != nil {
			t.Fatalf("decode landing_days: %v", err)
		}
		if len(days) != 14 {
			t.Fatalf("landing_days = %d days, want 14: %s", len(days), encoded)
		}
		for _, day := range days {
			if day.Landed != 0 {
				t.Errorf("%s landed = %d, want 0 with no landings", day.Day, day.Landed)
			}
		}
	})
}
