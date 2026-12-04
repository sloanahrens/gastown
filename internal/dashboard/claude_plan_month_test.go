package dashboard

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The plan's months run on the clock the week tests set: claudePlanNow is 16 Oct
// 2026, so the billing month a renewal day of 18 names is 18 Sep to 18 Oct, and
// the month before it is 18 Aug to 18 Sep. Every instant below is UTC, whose
// midnight is the month boundary a test can name.
func planDate(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// planWeek is a closed window of the usual seven days, ending as it resets.
func planWeek(resetsAt time.Time, pct float64) ClaudePlanWeek {
	return ClaudePlanWeek{
		StartAt:  resetsAt.Add(-claudePlanWeekDays * 24 * time.Hour).Unix(),
		ResetsAt: resetsAt.Unix(),
		FinalPct: pct,
	}
}

// planMonthCase is what one month's weeks must come to, with the fields of a
// case that expects nothing left at zero.
type planMonthCase struct {
	name    string
	weeks   []ClaudePlanWeek
	value   float64
	util    float64
	ceiling int
	avg     float64
	count   int
	prev    *float64
	open    bool
}

// The billing month is the plan's own rather than the calendar's, so a weekly
// window can straddle the day the plan renews. It is prorated into both months
// by its days: each month is charged the dollars of the week it held and the two
// add up to the whole week, so no week is counted twice or dropped between them.
func TestComputeClaudePlanMonthProratesAWindowAcrossTheRenewalDay(t *testing.T) {
	t.Parallel()

	pct := func(v float64) *float64 { return &v }
	for _, tt := range []planMonthCase{
		{
			name: "a week wholly inside the month",
			weeks: []ClaudePlanWeek{
				planWeek(planDate(2026, time.September, 27), 70),
			},
			value: 32.24, util: 16.12, avg: 70, count: 1,
		},
		{
			// Four of its seven days are in the month, three in the one before,
			// so $32.24 of week is split $18.42 and $13.82.
			name: "a week the renewal day cuts in two",
			weeks: []ClaudePlanWeek{
				planWeek(planDate(2026, time.September, 22), 70),
			},
			value: 18.42, util: 9.21, avg: 70, count: 1, prev: pct(6.91),
		},
		{
			// The month starts on the instant the window ends, and a window is
			// worth the days it holds: the last of its days is the day before.
			name: "a week that ends where the month starts",
			weeks: []ClaudePlanWeek{
				planWeek(planDate(2026, time.September, 18), 70),
			},
			prev: pct(16.12),
		},
		{
			// The week ends six days into the month, so one of its seven days is
			// in the month before; the other six count here at the ceiling.
			name: "a week one day of which is in the month before",
			weeks: []ClaudePlanWeek{
				planWeek(planDate(2026, time.September, 24), 100),
			},
			value: 39.47, util: 19.74, ceiling: 1, avg: 100, count: 1, prev: pct(3.29),
		},
		{
			name: "a week wholly in the month before",
			weeks: []ClaudePlanWeek{
				planWeek(planDate(2026, time.September, 8), 50),
			},
			prev: pct(11.52),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := ComputeClaudePlanMonth(tt.weeks, claudePlanNow, 200, ClaudePlanDefaultRenewalDay)

			if got := planDate(2026, time.September, 18).Unix(); m.StartAt != got {
				t.Errorf("month_start_at = %d, want the 18th of September (%d)", m.StartAt, got)
			}
			if got := planDate(2026, time.October, 18).Unix(); m.EndAt != got {
				t.Errorf("month_end_at = %d, want the 18th of October (%d)", m.EndAt, got)
			}
			checkPlanMonth(t, m, tt)
		})
	}
}

// A month of weeks: what they come to against the plan's price, how many of them
// ran to the ceiling, and the mean week. A week the history has no row for is
// missing from the count rather than read as a week at zero, and a month with no
// weeks at all reports that rather than a month nobody spent.
func TestComputeClaudePlanMonthCountsTheFixtureMonth(t *testing.T) {
	t.Parallel()

	prev := 11.52
	// The week before this billing month, then four of its own: two at the
	// ceiling, and the last still being spent, which counts at its latest
	// reading rather than at a closeout.
	before := planWeek(planDate(2026, time.August, 27), 50)
	w1 := planWeek(planDate(2026, time.September, 26), 95)
	w2 := planWeek(planDate(2026, time.October, 3), 40)
	w3 := planWeek(planDate(2026, time.October, 10), 100)
	open := planWeek(planDate(2026, time.October, 17), 12)
	open.InProgress = true

	for _, tt := range []planMonthCase{
		{
			name:  "the fixture month",
			weeks: []ClaudePlanWeek{before, w1, w2, w3, open},
			value: 113.74, util: 56.87, ceiling: 2, avg: 61.75, count: 4,
			prev: &prev, open: true,
		},
		{
			// A week the history never got: the dashboard was down, or the
			// samples it would have been folded from have rotated out. The month
			// reports the weeks it has, and the missing one is missing.
			name:  "a month with a missing week",
			weeks: []ClaudePlanWeek{before, w1, w3, open},
			value: 95.32, util: 47.66, ceiling: 2, avg: 69, count: 3,
			prev: &prev, open: true,
		},
		{
			name:  "no history",
			weeks: nil,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			checkPlanMonth(t, ComputeClaudePlanMonth(tt.weeks, claudePlanNow, 200, ClaudePlanDefaultRenewalDay), tt)
		})
	}
}

// The month says how many of its weeks it did not measure: the windows on the
// newest known window's seven-day grid whose reset has passed and that the month
// would count too, yet that the history holds no row for. A hole where a
// closeout never landed is one, the running window whose reset is still ahead is
// not, and with no window known nothing is claimed missing.
func TestClaudePlanMonthCountsUnmeasuredWeeks(t *testing.T) {
	t.Parallel()

	// The billing month runs 18 September to 18 October, so the window resetting
	// on the 19th has one of its seven days, the 18th, inside the month.
	sep19 := planWeek(planDate(2026, time.September, 19), 40)
	sep26 := planWeek(planDate(2026, time.September, 26), 50)
	oct3 := planWeek(planDate(2026, time.October, 3), 60)
	oct10 := planWeek(planDate(2026, time.October, 10), 70)
	open := planWeek(planDate(2026, time.October, 17), 20)
	open.InProgress = true

	for _, tt := range []struct {
		name  string
		weeks []ClaudePlanWeek
		want  int
	}{
		{
			// The 3 October window is the hole between the September and October rows.
			name:  "a hole between two recorded weeks",
			weeks: []ClaudePlanWeek{sep19, sep26, oct10, open},
			want:  1,
		},
		{
			name:  "a full month",
			weeks: []ClaudePlanWeek{sep19, sep26, oct3, oct10, open},
			want:  0,
		},
		{
			// Only the 10 October window is missing; the open window that resets
			// on the 17th is still running, so it is not one of the unmeasured.
			name:  "the open week is not counted",
			weeks: []ClaudePlanWeek{sep19, sep26, oct3, open},
			want:  1,
		},
		{
			name:  "no known window",
			weeks: nil,
			want:  0,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := ComputeClaudePlanMonth(tt.weeks, claudePlanNow, 200, ClaudePlanDefaultRenewalDay)
			if m.WeeksUnmeasured != tt.want {
				t.Errorf("month_weeks_unmeasured = %d, want %d", m.WeeksUnmeasured, tt.want)
			}
		})
	}
}

// A week whose figure ran past 100 percent is a week the plan reset in, not a
// mis-measure, so the month names it with the day it ended and why, for the
// month before as well as this one; a week at or under 100 is named not at all
// and moves no total. The provider's hover carries the note too.
func TestClaudePlanNotesAWeekOver100(t *testing.T) {
	t.Parallel()

	sep25 := planWeek(planDate(2026, time.September, 25), 142)
	sep8 := planWeek(planDate(2026, time.September, 8), 110)
	for _, tt := range []struct {
		name  string
		weeks []ClaudePlanWeek
		want  string
	}{
		{"a 142 week", []ClaudePlanWeek{sep25},
			"week ending 09-25 counts 142%: the plan reset mid-week"},
		{"a week in each month", []ClaudePlanWeek{sep25, sep8},
			"week ending 09-08 counts 110%: the plan reset mid-week; week ending 09-25 counts 142%: the plan reset mid-week"},
		{"a week the renewal day cuts in two", []ClaudePlanWeek{planWeek(planDate(2026, time.September, 22), 131)},
			"week ending 09-22 counts 131%: the plan reset mid-week"},
		{"a week in neither month", []ClaudePlanWeek{planWeek(planDate(2026, time.August, 1), 142)}, ""},
		{"a week at 100", []ClaudePlanWeek{planWeek(planDate(2026, time.September, 25), 100)}, ""},
		{"a week at 70", []ClaudePlanWeek{planWeek(planDate(2026, time.September, 27), 70)}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := ComputeClaudePlanMonth(tt.weeks, claudePlanNow, 200, ClaudePlanDefaultRenewalDay)
			if m.OverWeekNote != tt.want {
				t.Errorf("month_over_week_note = %q, want %q", m.OverWeekNote, tt.want)
			}
		})
	}

	// A week under 100 counts as it did before the note existed.
	under := ComputeClaudePlanMonth([]ClaudePlanWeek{planWeek(planDate(2026, time.September, 27), 70)},
		claudePlanNow, 200, ClaudePlanDefaultRenewalDay)
	checkPlanMonth(t, under, planMonthCase{value: 32.24, util: 16.12, avg: 70, count: 1})
	// The hover carries the note a 142 week yields.
	over := ComputeClaudePlanMonth([]ClaudePlanWeek{sep25}, claudePlanNow, 200, ClaudePlanDefaultRenewalDay)
	plan, charts := claudeFixture()
	plan.ClaudePlanMonth = over
	if p := claudeCostProvider(claudePlanNow, nil, plan, charts, nil); !slices.Contains(p.Detail, over.OverWeekNote) {
		t.Errorf("detail %q does not carry the month's note %q", p.Detail, over.OverWeekNote)
	}
}

// checkPlanMonth is the month's arithmetic, field by field.
func checkPlanMonth(t *testing.T, m ClaudePlanMonth, tt planMonthCase) {
	t.Helper()

	for _, f := range []struct {
		name string
		got  float64
		want float64
	}{
		{"month_value_used_usd", m.ValueUsedUSD, tt.value},
		{"month_utilization_pct", m.UtilizationPct, tt.util},
		{"avg_weekly_pct", m.AvgWeeklyPct, tt.avg},
	} {
		if !near(f.got, f.want) {
			t.Errorf("%s = %v, want %v", f.name, f.got, f.want)
		}
	}
	if m.WeeksAtCeiling != tt.ceiling {
		t.Errorf("weeks_at_ceiling = %d, want %d", m.WeeksAtCeiling, tt.ceiling)
	}
	if m.WeeksCounted != tt.count {
		t.Errorf("month_weeks = %d, want %d", m.WeeksCounted, tt.count)
	}
	if m.OpenWeek != tt.open {
		t.Errorf("month_open_week = %v, want %v", m.OpenWeek, tt.open)
	}
	switch {
	case tt.prev == nil && m.PrevUtilizationPct != nil:
		t.Errorf("prev_month_utilization_pct = %v, want null", *m.PrevUtilizationPct)
	case tt.prev != nil && m.PrevUtilizationPct == nil:
		t.Errorf("prev_month_utilization_pct = null, want %v", *tt.prev)
	case tt.prev != nil && !near(*m.PrevUtilizationPct, *tt.prev):
		t.Errorf("prev_month_utilization_pct = %v, want %v", *m.PrevUtilizationPct, *tt.prev)
	}
}

// The billing month's bounds, case by case: the renewal day at or before now
// and the next one, so the months tile whatever day the operator renews on.
func TestClaudePlanBillingMonthBounds(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name       string
		now        time.Time
		renewalDay int
		start, end time.Time
	}{
		{"a mid-month instant", planDate(2026, time.October, 16), 18,
			planDate(2026, time.September, 18), planDate(2026, time.October, 18)},
		{"the renewal day itself belongs to the month it starts",
			planDate(2026, time.September, 18), 18,
			planDate(2026, time.September, 18), planDate(2026, time.October, 18)},
		{"the instant before it belongs to the month before",
			planDate(2026, time.September, 17), 18,
			planDate(2026, time.August, 18), planDate(2026, time.September, 18)},
		{"the first of the month", planDate(2026, time.October, 16), 1,
			planDate(2026, time.October, 1), planDate(2026, time.November, 1)},
		{"the last of the month in a month too short for it",
			planDate(2026, time.February, 20), 31,
			planDate(2026, time.January, 31), planDate(2026, time.February, 28)},
		{"the month after one that was too short",
			planDate(2026, time.March, 5), 31,
			planDate(2026, time.February, 28), planDate(2026, time.March, 31)},
		{"the last of the month in a leap February",
			planDate(2028, time.February, 10), 29,
			planDate(2028, time.January, 29), planDate(2028, time.February, 29)},
		{"a day no month has falls back to the default",
			planDate(2026, time.October, 16), 0,
			planDate(2026, time.September, 18), planDate(2026, time.October, 18)},
		{"a day past the end of every month falls back to the default",
			planDate(2026, time.October, 16), 32,
			planDate(2026, time.September, 18), planDate(2026, time.October, 18)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			start, end := claudePlanBillingMonth(tt.now, tt.renewalDay)
			if !start.Equal(tt.start) || !end.Equal(tt.end) {
				t.Errorf("the billing month of %s on renewal day %d = %s to %s, want %s to %s",
					tt.now.Format(time.RFC3339), tt.renewalDay,
					start.Format(time.RFC3339), end.Format(time.RFC3339),
					tt.start.Format(time.RFC3339), tt.end.Format(time.RFC3339))
			}
			// One month's end is the next one's start, which is what makes the
			// trend a comparison of months rather than of overlapping spans.
			if prev, _ := claudePlanBillingMonth(start.Add(-time.Second), tt.renewalDay); !prev.Before(start) {
				t.Errorf("the month before %s starts at %s, at or after it", start.Format(time.RFC3339), prev.Format(time.RFC3339))
			}
		})
	}
}

// The month's fields reach the page flat on the payload and under the names the
// reader reports them by, since the line's suffix and its hover read them off
// State.ClaudePlan's own JSON.
func TestClaudePlanMonthReachesThePayload(t *testing.T) {
	t.Parallel()

	// The week the samples are still spending: the payload that carries an open
	// month is the one the page draws its suffix from.
	open := planWeek(planDate(2026, time.October, 19), 95)
	open.InProgress = true
	body, err := json.Marshal(ClaudePlan{ClaudePlanMonth: ComputeClaudePlanMonth(
		[]ClaudePlanWeek{open}, claudePlanNow, 200, 18)})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"month_start_at"`, `"month_end_at"`, `"month_value_used_usd"`, `"month_utilization_pct"`,
		`"weeks_at_ceiling"`, `"avg_weekly_pct"`, `"month_weeks"`, `"month_weeks_unmeasured"`, `"month_open_week"`,
		`"prev_month_utilization_pct"`,
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the payload carries no %s: %s", want, body)
		}
	}
	// The month is a picture so far, not a closed account, and the page says so
	// from this field alone.
	if !strings.Contains(string(body), `"month_open_week":true`) {
		t.Errorf("the payload does not mark the month open: %s", body)
	}
}

// Two closeouts for one window, as two pollers can leave, count as one week.
func TestReadClaudePlanWeeksCountsADuplicatedCloseoutOnce(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), claudePlanWeeksFile)
	week := planWeek(planDate(2026, time.October, 12), 95)
	twin := week
	twin.ResetsAt += 3
	if err := appendClaudePlanWeeks(path, []ClaudePlanWeek{week, twin}); err != nil {
		t.Fatal(err)
	}

	weeks, err := readClaudePlanWeeks(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(weeks) != 1 {
		t.Errorf("the history reads as %d weeks, want the one window: %+v", len(weeks), weeks)
	}
}

// A month the history holds but the series has aged past is still reported: the
// weekly rows are what the rollup reads, and the samples are only where they
// come from.
func TestClaudePlanReaderKeepsTheMonthsTheSeriesHasForgotten(t *testing.T) {
	t.Parallel()

	resets := planDate(2026, time.October, 12)
	path := claudePlanFile(t, planLine(claudePlanNow, 4, 14, planDate(2026, time.October, 19).Unix()))
	if err := appendClaudePlanWeeks(claudePlanWeeksPath(path), []ClaudePlanWeek{
		{StartAt: resets.Add(-claudePlanWeekDays * 24 * time.Hour).Unix(), ResetsAt: resets.Unix(), FinalPct: 95},
	}); err != nil {
		t.Fatal(err)
	}

	p := NewClaudePlanReader(path, 200).Read(claudePlanNow)
	if p.WeeksAtCeiling != 1 || p.WeeksCounted != 2 {
		t.Errorf("the read counted %d weeks with %d at the ceiling, want the history's 95%% week and the open one",
			p.WeeksCounted, p.WeeksAtCeiling)
	}
	if p.AvgWeeklyPct != 54.5 {
		t.Errorf("avg_weekly_pct = %v, want the mean of the history's 95 and the open 14", p.AvgWeeklyPct)
	}
}

// A window both the history and the series name closes at the larger figure,
// since the percentage only rises within one (gt-9sfwj8).
func TestClaudePlanLargerCloseoutWins(t *testing.T) {
	t.Parallel()

	resets := planDate(2026, time.October, 12)
	open := planDate(2026, time.October, 19).Unix()
	closedSeries := []string{
		planLine(planDate(2026, time.October, 10), 5, 30, resets.Unix()),
		planLine(planDate(2026, time.October, 11), 5, 90, resets.Unix()),
	}
	for _, tt := range []struct {
		name        string
		lines       []string
		history     []ClaudePlanWeek
		wantCounted int
		wantAvg     float64
		wantCeiling int
	}{
		{
			name:        "a history row of 0 yields the series' last reading",
			lines:       closedSeries,
			history:     []ClaudePlanWeek{planWeek(resets, 0)},
			wantCounted: 1,
			wantAvg:     90,
			wantCeiling: 1,
		},
		{
			name:        "a history row of 40 yields the series' last reading",
			lines:       closedSeries,
			history:     []ClaudePlanWeek{planWeek(resets, 40)},
			wantCounted: 1,
			wantAvg:     90,
			wantCeiling: 1,
		},
		{
			name:        "a history row above the series' last reading is kept",
			lines:       closedSeries,
			history:     []ClaudePlanWeek{planWeek(resets, 95)},
			wantCounted: 1,
			wantAvg:     95,
			wantCeiling: 1,
		},
		{
			// The month is the mean of the history's 50 and the open window's 14.
			name:        "a window only the history names is unchanged",
			lines:       []string{planLine(claudePlanNow, 4, 14, open)},
			history:     []ClaudePlanWeek{planWeek(resets, 50)},
			wantCounted: 2,
			wantAvg:     32,
			wantCeiling: 0,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := claudePlanFile(t, tt.lines...)
			if err := appendClaudePlanWeeks(claudePlanWeeksPath(path), tt.history); err != nil {
				t.Fatal(err)
			}

			p := NewClaudePlanReader(path, 200).Read(claudePlanNow)
			if p.Unavailable || p.StateError != "" {
				t.Fatalf("the poll read an unavailable meter or failed a state write: %+v", p)
			}
			if p.WeeksCounted != tt.wantCounted {
				t.Errorf("month_weeks = %d, want %d: a window must not be counted twice", p.WeeksCounted, tt.wantCounted)
			}
			if p.AvgWeeklyPct != tt.wantAvg {
				t.Errorf("avg_weekly_pct = %v, want %v", p.AvgWeeklyPct, tt.wantAvg)
			}
			if p.WeeksAtCeiling != tt.wantCeiling {
				t.Errorf("weeks_at_ceiling = %d, want %d", p.WeeksAtCeiling, tt.wantCeiling)
			}
		})
	}
}

// A poll that first meets a reset after the tail has grown past the readings
// that named the week before it still closes that week: its last percentage is
// the newest reading from before its reset, so a reset nothing polled across
// leaves no hole in the month (gt-qt4os).
func TestClaudePlanCloseoutSurvivesAGap(t *testing.T) {
	t.Parallel()

	open := planDate(2026, time.October, 19).Unix()
	for _, tt := range []struct {
		name        string
		samples     []string
		wantCounted int
	}{
		{
			// Every reading the tail still holds came after its reset, so the week
			// has no last reading and the month counts one fewer.
			name: "the tail has outgrown the week's readings",
			samples: []string{
				planLine(planDate(2026, time.October, 14), 4, 12, open),
				planLine(claudePlanNow, 4, 14, open),
			},
			wantCounted: 3,
		},
		{
			// A reading from before the reset survives, so it is the week's last.
			name: "a reading from before the reset survives",
			samples: []string{
				planLine(planDate(2026, time.October, 4), 3, 80, planDate(2026, time.October, 5).Unix()),
				planLine(planDate(2026, time.October, 14), 4, 12, open),
				planLine(claudePlanNow, 4, 14, open),
			},
			wantCounted: 4,
		},
		{
			// A reading of 0 before the reset is a real reading, so the week counts at 0.
			name: "a reading of 0 before the reset counts at 0",
			samples: []string{
				planLine(planDate(2026, time.October, 4), 3, 0, planDate(2026, time.October, 5).Unix()),
				planLine(planDate(2026, time.October, 14), 4, 12, open),
				planLine(claudePlanNow, 4, 14, open),
			},
			wantCounted: 4,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := claudePlanFile(t, tt.samples...)
			if err := appendClaudePlanWeeks(claudePlanWeeksPath(path), []ClaudePlanWeek{
				planWeek(planDate(2026, time.September, 28), 70),
				planWeek(planDate(2026, time.October, 5), 66),
			}); err != nil {
				t.Fatal(err)
			}

			p := NewClaudePlanReader(path, 200).Read(claudePlanNow)
			if p.Unavailable {
				t.Fatalf("the poll read an unavailable meter: %+v", p)
			}
			if p.WeeksCounted != tt.wantCounted {
				t.Errorf("month_weeks = %d, want %d", p.WeeksCounted, tt.wantCounted)
			}
		})
	}
}

// A series longer than the tail read keeps its early weeks: a week whose readings
// all lie before the tail is closed at its last reading, not left out because
// the tail no longer holds it (gt-qr5tha).
func TestClaudePlanReaderClosesWeeksFromTheWholeSeries(t *testing.T) {
	t.Parallel()

	early := planDate(2026, time.October, 5)
	open := planDate(2026, time.October, 19).Unix()
	lines := []string{
		planLine(planDate(2026, time.October, 3), 4, 60, early.Unix()),
		planLine(planDate(2026, time.October, 4), 4, 66, early.Unix()),
	}
	// Readings of the open window fill the file past the tail read, so the early
	// week's readings lie before the tail.
	filler := planDate(2026, time.October, 6)
	for i := 0; i < 4000; i++ {
		lines = append(lines, planLine(filler.Add(time.Duration(i)*time.Minute), 1, 1, open))
	}
	lines = append(lines, planLine(claudePlanNow, 4, 14, open))
	path := claudePlanFile(t, lines...)

	tail, err := readClaudePlanSamples(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range tail {
		if claudePlanSameWindow(s.SevenDayResetsAt, early.Unix()) {
			t.Fatalf("the tail read holds a reading of the early week, so the fixture does not outgrow the tail: %+v", s)
		}
	}

	p := NewClaudePlanReader(path, 200).Read(claudePlanNow)
	if p.Unavailable || p.StateError != "" {
		t.Fatalf("the poll read an unavailable meter or reported an error: %+v", p)
	}
	// The tail no longer holds the early week, so only the whole read can give
	// it its last reading: the month counts it and the open week.
	if p.WeeksCounted != 2 {
		t.Errorf("month_weeks = %d, want the early week and the open one", p.WeeksCounted)
	}
}

// readClaudePlanSeries returns the open error of a missing path and the read
// error of a directory: no samples either way.
func TestReadClaudePlanSeries(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, tt := range []struct {
		name    string
		path    string
		missing bool
	}{
		{name: "a missing path is the open error", path: filepath.Join(dir, "samples.jsonl"), missing: true},
		{name: "a directory is the read error", path: dir},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			samples, err := readClaudePlanSeries(tt.path)
			if err == nil {
				t.Fatalf("read %d samples from %s, want an error", len(samples), tt.path)
			}
			if got := errors.Is(err, fs.ErrNotExist); got != tt.missing {
				t.Errorf("the error is %v, want missing %v", err, tt.missing)
			}
		})
	}
}

// A line that will not parse is skipped by the whole read, as the tail read skips
// one, so a torn append does not cost the series its other readings.
func TestReadClaudePlanSeriesSkipsALineThatDoesNotParse(t *testing.T) {
	t.Parallel()

	resets := planDate(2026, time.October, 19).Unix()
	first := planDate(2026, time.October, 3)
	last := planDate(2026, time.October, 4)
	path := claudePlanFile(t,
		planLine(first, 0, 30, resets),
		`{"t":`,
		planLine(last, 0, 31, resets),
	)

	got, err := readClaudePlanSeries(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []ClaudePlanSample{planSample(first, 30, resets), planSample(last, 31, resets)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the whole read gave %+v, want %+v", got, want)
	}
}

// A whole read that fails on a line too long to scan, before the tail, leaves the
// poll on the tail: the meter and the closeouts read what the tail holds, and the
// failure is reported as the series read (gt-qr5tha).
func TestClaudePlanReaderFallsBackToTheTailWhenTheWholeReadFails(t *testing.T) {
	t.Parallel()

	early := planDate(2026, time.October, 5).Unix()
	open := planDate(2026, time.October, 19).Unix()
	closed := planDate(2026, time.October, 12)
	lines := []string{
		// A dated reading before the line the whole read cannot scan.
		planLine(planDate(2026, time.October, 4), 4, 60, early),
		// A line the whole read cannot scan sits before the tail, so only the whole
		// read meets it.
		strings.Repeat("x", claudePlanMaxLineBytes+1),
	}
	// Filler of the open window pushes the file past the tail read.
	filler := planDate(2026, time.October, 6)
	for i := 0; i < 4000; i++ {
		lines = append(lines, planLine(filler.Add(time.Duration(i)*time.Minute), 1, 1, open))
	}
	lines = append(lines,
		planLine(planDate(2026, time.October, 10), 4, 66, closed.Unix()),
		planLine(claudePlanNow, 4, 14, open),
	)
	path := claudePlanFile(t, lines...)

	p := NewClaudePlanReader(path, 200).Read(claudePlanNow)
	if p.Unavailable {
		t.Fatalf("the tail read failed, want the meter drawn from the tail: %+v", p)
	}
	if !strings.Contains(p.StateError, "series read") {
		t.Errorf("state_error = %q, want it to name the series read", p.StateError)
	}
	// Only the tail holds the closed week's readings: the early week sits before
	// the tail and is not closed, which is what a whole read would have done.
	if p.WeeksCounted != 2 {
		t.Errorf("month_weeks = %d, want the tail's closed week and the open one", p.WeeksCounted)
	}
}

// Every week a poll missed counts in the month, oldest first, each at the last
// reading the tail holds from before its reset.
func TestClaudePlanReaderCarriesEveryMissedWeek(t *testing.T) {
	t.Parallel()

	open := planDate(2026, time.October, 19).Unix()
	path := claudePlanFile(t,
		planLine(planDate(2026, time.September, 26), 3, 50, planDate(2026, time.September, 28).Unix()),
		planLine(planDate(2026, time.October, 14), 4, 12, open),
		planLine(claudePlanNow, 4, 14, open),
	)
	if err := appendClaudePlanWeeks(claudePlanWeeksPath(path), []ClaudePlanWeek{
		planWeek(planDate(2026, time.September, 21), 70),
	}); err != nil {
		t.Fatal(err)
	}

	p := NewClaudePlanReader(path, 200).Read(claudePlanNow)
	// The history's week, the three carried ones and the open week.
	if p.WeeksCounted != 5 {
		t.Errorf("month_weeks = %d, want the history's week, the three it missed and the open one", p.WeeksCounted)
	}
}

// The carry leaves a window alone when its reset has not passed or when a sample
// already names it; an empty history carries nothing.
func TestClaudePlanCarryGuards(t *testing.T) {
	t.Parallel()

	oct := func(d int) time.Time { return planDate(2026, time.October, d) }
	for _, tt := range []struct {
		name        string
		history     []ClaudePlanWeek
		samples     []string
		wantCounted int
	}{
		{
			// Nothing is recorded yet, so there is no hole to fill.
			name: "an empty history carries nothing",
			samples: []string{
				planLine(oct(14), 4, 12, oct(19).Unix()),
				planLine(claudePlanNow, 4, 14, oct(19).Unix()),
			},
			wantCounted: 1,
		},
		{
			// The newest window's reset is still ahead, so only the week before it
			// closes, at the reading the tail holds from before its reset; the
			// reset ahead is never counted.
			name:    "a reset still ahead is not closed",
			history: []ClaudePlanWeek{planWeek(oct(5), 66)},
			samples: []string{
				planLine(oct(4), 3, 50, oct(5).Unix()),
				planLine(oct(14), 4, 12, oct(26).Unix()),
				planLine(claudePlanNow, 4, 14, oct(26).Unix()),
			},
			wantCounted: 2,
		},
		{
			// A sample names the week, so its own last reading stands and the
			// carry does not replace it.
			name:    "a week a sample names keeps the sample's reading",
			history: []ClaudePlanWeek{planWeek(oct(5), 66)},
			samples: []string{
				planLine(oct(11), 3, 33, oct(12).Unix()),
				planLine(oct(14), 4, 40, oct(12).Unix()),
				planLine(claudePlanNow, 4, 14, oct(19).Unix()),
			},
			wantCounted: 3,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := claudePlanFile(t, tt.samples...)
			if len(tt.history) > 0 {
				if err := appendClaudePlanWeeks(claudePlanWeeksPath(path), tt.history); err != nil {
					t.Fatal(err)
				}
			}

			p := NewClaudePlanReader(path, 200).Read(claudePlanNow)
			if p.WeeksCounted != tt.wantCounted {
				t.Errorf("month_weeks = %d, want %d", p.WeeksCounted, tt.wantCounted)
			}
		})
	}
}
