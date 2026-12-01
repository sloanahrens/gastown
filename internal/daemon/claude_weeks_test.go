package daemon

import (
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dashboard"
)

func pctAt(v float64) *float64         { return &v }
func instantAt(t time.Time) *time.Time { return &t }

func TestClaudePlanSamplesFromRows(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	fiveReset, weekReset := base.Add(3*time.Hour), base.Add(72*time.Hour)
	row := func(off time.Duration, sevenPct float64) beads.Sample {
		return beads.Sample{At: base.Add(off), FiveHourPct: pctAt(41), FiveHourResetsAt: instantAt(fiveReset),
			SevenDayPct: pctAt(sevenPct), SevenDayResetsAt: instantAt(weekReset)}
	}
	drop := func(edit func(*beads.Sample)) beads.Sample {
		s := row(0, 9)
		edit(&s)
		return s
	}
	sample := func(off time.Duration, sevenPct float64) dashboard.ClaudePlanSample {
		return dashboard.ClaudePlanSample{T: base.Add(off).Unix(), FiveHour: 41, SevenDay: sevenPct, FiveHourResetsAt: fiveReset.Unix(), SevenDayResetsAt: weekReset.Unix()}
	}
	cases := []struct {
		name string
		rows []beads.Sample
		want []dashboard.ClaudePlanSample
	}{
		{"complete rows come back oldest first", []beads.Sample{row(2*time.Minute, 12), row(0, 10), row(time.Minute, 11)},
			[]dashboard.ClaudePlanSample{sample(0, 10), sample(time.Minute, 11), sample(2*time.Minute, 12)}},
		{"a row with no time is skipped", []beads.Sample{drop(func(s *beads.Sample) { s.At = time.Time{} }), row(time.Minute, 10)},
			[]dashboard.ClaudePlanSample{sample(time.Minute, 10)}},
		{"a row with no seven-day percentage is skipped", []beads.Sample{drop(func(s *beads.Sample) { s.SevenDayPct = nil }), row(time.Minute, 10)},
			[]dashboard.ClaudePlanSample{sample(time.Minute, 10)}},
		{"a row with no seven-day reset is skipped", []beads.Sample{drop(func(s *beads.Sample) { s.SevenDayResetsAt = nil }), row(time.Minute, 10)},
			[]dashboard.ClaudePlanSample{sample(time.Minute, 10)}},
		{"a row with a zero seven-day reset is skipped", []beads.Sample{drop(func(s *beads.Sample) { s.SevenDayResetsAt = instantAt(time.Time{}) }), row(time.Minute, 10)},
			[]dashboard.ClaudePlanSample{sample(time.Minute, 10)}},
		{"a row without five-hour fields is kept with them at zero", []beads.Sample{drop(func(s *beads.Sample) { s.FiveHourPct, s.FiveHourResetsAt = nil, nil })},
			[]dashboard.ClaudePlanSample{{T: base.Unix(), SevenDay: 9, SevenDayResetsAt: weekReset.Unix()}}},
		{"a zero five-hour reset reads as no reset", []beads.Sample{drop(func(s *beads.Sample) { s.FiveHourResetsAt = instantAt(time.Time{}) })},
			[]dashboard.ClaudePlanSample{{T: base.Unix(), FiveHour: 41, SevenDay: 9, SevenDayResetsAt: weekReset.Unix()}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := claudePlanSamplesFromRows(c.rows); !reflect.DeepEqual(got, c.want) {
				t.Errorf("claudePlanSamplesFromRows() = %+v, want %+v", got, c.want)
			}
		})
	}
}
