package dashboard

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// The Claude plan's month rollup folds the weekly windows into the plan's own
// billing month, which runs from one renewal day to the next, so the operator
// can see whether a $200 plan is the right size (gt-bcq4m). The daemon records
// the closed windows in weeks.jsonl; the reader only reads that history (gt-3a3ave).

const (
	// ClaudePlanDefaultRenewalDay is the renewal day when the operator names none.
	ClaudePlanDefaultRenewalDay = 18

	// ClaudePlanCeilingPct is the weekly percentage that counts as a week at the
	// ceiling; the page mirrors it for the line's color.
	ClaudePlanCeilingPct = 90.0

	// claudePlanWeeksFile is the closeout history, one row per window.
	claudePlanWeeksFile = "weeks.jsonl"

	// claudePlanMaxWeekLineBytes caps one history row; a real row is under a hundred bytes.
	claudePlanMaxWeekLineBytes = 64 << 10
)

// ClaudePlanWeek is one weekly window as the rollup reads it.
type ClaudePlanWeek struct {
	// StartAt and ResetsAt bound the window in epoch seconds; ResetsAt identifies it.
	StartAt  int64 `json:"start_at"`
	ResetsAt int64 `json:"resets_at"`
	// FinalPct is the window's last reading: where it ended, or where it stands
	// while InProgress.
	FinalPct float64 `json:"final_pct"`
	// InProgress marks the window the newest reading is in. It is counted in the
	// month but never recorded, since its percentage is not final.
	InProgress bool `json:"in_progress,omitempty"`
}

// ClaudePlanMonth is the billing month's rollup, embedded in ClaudePlan so the
// page reads week and month off one payload.
type ClaudePlanMonth struct {
	// StartAt and EndAt are the billing month's bounds in epoch seconds.
	StartAt int64 `json:"month_start_at"`
	EndAt   int64 `json:"month_end_at"`
	// ValueUsedUSD is the month's share of its weeks' value, and UtilizationPct
	// that over the plan's price. Both stay zero when no week is counted.
	ValueUsedUSD   float64 `json:"month_value_used_usd"`
	UtilizationPct float64 `json:"month_utilization_pct"`
	// WeeksAtCeiling counts whole weeks that reached ClaudePlanCeilingPct, and
	// AvgWeeklyPct is the mean of the month's weeks.
	WeeksAtCeiling int     `json:"weeks_at_ceiling"`
	AvgWeeklyPct   float64 `json:"avg_weekly_pct"`
	// WeeksCounted is zero when the history holds no week of the month; the page
	// reads that as no month to report, never as 0% of the plan.
	WeeksCounted int `json:"month_weeks"`
	// WeeksUnmeasured counts the weekly windows of the month that the history
	// holds no row for: their reset has passed and the month would count them,
	// yet no closeout measured them. They lie on the seven-day grid of the newest
	// window known, and it is zero when no window is known.
	WeeksUnmeasured int `json:"month_weeks_unmeasured"`
	// OpenWeek says a counted week is still running.
	OpenWeek bool `json:"month_open_week"`
	// PrevUtilizationPct is the previous billing month's utilization, null when
	// the history holds none of its weeks.
	PrevUtilizationPct *float64 `json:"prev_month_utilization_pct"`
	// OverWeekNote names each counted week of this billing month or the one
	// before whose figure ran past the weekly limit, saying the plan reset
	// mid-week: the week spans two plan windows, so its reading is more than a
	// week's limit and is not a mis-measure. Empty when no counted week is over.
	OverWeekNote string `json:"month_over_week_note,omitempty"`
}

// ComputeClaudePlanMonth folds weeks into the rollup of the billing month
// containing now, pricing them against planUSDMonth. Dollars are prorated by the
// days of each window inside the month; the ceiling count and the mean take
// whole windows.
func ComputeClaudePlanMonth(weeks []ClaudePlanWeek, now time.Time, planUSDMonth float64, renewalDay int) ClaudePlanMonth {
	price := planUSD(planUSDMonth)
	weeklyUSD := roundTo2(price * claudePlanWeekDays / claudePlanMonthDays)
	start, end := claudePlanBillingMonth(now, renewalDay)
	m := ClaudePlanMonth{StartAt: start.Unix(), EndAt: end.Unix()}

	month := claudePlanMonthFold(weeks, start, end, weeklyUSD)
	m.ValueUsedUSD, m.WeeksCounted, m.WeeksAtCeiling = month.valueUSD, month.weeks, month.atCeiling
	m.AvgWeeklyPct, m.OpenWeek = month.avgPct, month.openWeek
	if m.WeeksCounted > 0 {
		m.UtilizationPct = roundTo2(m.ValueUsedUSD / price * 100)
	}
	m.WeeksUnmeasured = claudePlanUnmeasuredWeeks(weeks, start, end, now)

	// The previous month is the one that ends where this one starts, so the two
	// tile whatever the renewal day is.
	prevStart, _ := claudePlanBillingMonth(start.Add(-time.Second), renewalDay)
	if prev := claudePlanMonthFold(weeks, prevStart, start, weeklyUSD); prev.weeks > 0 {
		pct := roundTo2(prev.valueUSD / price * 100)
		m.PrevUtilizationPct = &pct
	}
	m.OverWeekNote = claudePlanOverWeekNote(weeks, prevStart, end, now.Location())
	return m
}

// claudePlanOverWeekNote names each week of [start, end) whose figure ran past
// the weekly limit, oldest first, as "week ending MM-DD counts N%: the plan
// reset mid-week", joined with "; ". start is the previous billing month's
// start, so the span covers the month before as well as this one: the page
// draws that month beside this one. A week counts when the month fold would
// count it, so a window the renewal day cuts in two, which both months count,
// is one week and is named once. Empty means no counted week is over.
func claudePlanOverWeekNote(weeks []ClaudePlanWeek, start, end time.Time, loc *time.Location) string {
	ordered := slices.Clone(weeks)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].ResetsAt < ordered[j].ResetsAt })
	var notes []string
	for _, w := range ordered {
		if w.FinalPct <= claudePlanLimitPct || claudePlanWindowShare(w, start, end) <= 0 {
			continue
		}
		notes = append(notes, "week ending "+time.Unix(w.ResetsAt, 0).In(loc).Format("01-02")+
			" counts "+claudePct(w.FinalPct)+": the plan reset mid-week")
	}
	return strings.Join(notes, "; ")
}

// claudePlanMonthTotals is one billing month's share of the weeks.
type claudePlanMonthTotals struct {
	valueUSD  float64
	weeks     int
	atCeiling int
	avgPct    float64
	openWeek  bool
}

// claudePlanMonthFold folds the weeks with a day inside [start, end). A window
// of no length has no day in any month and drops out here.
func claudePlanMonthFold(weeks []ClaudePlanWeek, start, end time.Time, weeklyUSD float64) claudePlanMonthTotals {
	var t claudePlanMonthTotals
	var sumPct float64
	for _, w := range weeks {
		share := claudePlanWindowShare(w, start, end)
		if share <= 0 {
			continue
		}
		t.valueUSD += w.FinalPct / claudePlanLimitPct * weeklyUSD * share
		t.weeks++
		sumPct += w.FinalPct
		if w.FinalPct >= ClaudePlanCeilingPct {
			t.atCeiling++
		}
		t.openWeek = t.openWeek || w.InProgress
	}
	t.valueUSD = roundTo2(t.valueUSD)
	if t.weeks > 0 {
		t.avgPct = roundTo2(sumPct / float64(t.weeks))
	}
	return t
}

// claudePlanWindowShare is the fraction of a window's span inside [start, end).
func claudePlanWindowShare(w ClaudePlanWeek, start, end time.Time) float64 {
	span := w.ResetsAt - w.StartAt
	if span <= 0 {
		return 0
	}
	from, to := max(w.StartAt, start.Unix()), min(w.ResetsAt, end.Unix())
	if to <= from {
		return 0
	}
	return float64(to-from) / float64(span)
}

// claudePlanUnmeasuredWeeks counts the billing month's weekly windows the weeks
// hold no row for, on the seven-day grid of the newest window the weeks name, so
// a hole where a closeout never landed is told from a month that merely began or
// ended mid-week. A window counts when its reset has passed and the month fold
// would count it too (claudePlanWindowShare above zero); a still-running window
// or one wholly outside the month does not. With no known window it is zero.
func claudePlanUnmeasuredWeeks(weeks []ClaudePlanWeek, start, end time.Time, now time.Time) int {
	var newest int64
	for _, w := range weeks {
		newest = max(newest, w.ResetsAt)
	}
	if newest <= 0 {
		return 0
	}
	// Step the anchor down whole weeks to or below the month's end, keeping its
	// place on the grid; the windows above it have no day inside the month, and a
	// history row far in the future would otherwise make the walk that long.
	if newest > end.Unix() {
		newest -= (newest - end.Unix()) / claudePlanWeekSecs * claudePlanWeekSecs
	}
	var n int
	for resetsAt := newest; resetsAt > start.Unix(); resetsAt -= claudePlanWeekSecs {
		if resetsAt > now.Unix() {
			continue
		}
		w := ClaudePlanWeek{StartAt: resetsAt - claudePlanWeekSecs, ResetsAt: resetsAt}
		if claudePlanWindowShare(w, start, end) <= 0 || claudePlanHasWeek(weeks, w) {
			continue
		}
		n++
	}
	return n
}

// claudePlanBillingMonth is the span between the renewal instant at or before
// now and the next one.
func claudePlanBillingMonth(now time.Time, renewalDay int) (start, end time.Time) {
	start = claudePlanRenewalOnOrBefore(now, renewalDay)
	return start, claudePlanRenewalAfter(start, renewalDay)
}

// claudePlanRenewalOnOrBefore is the renewal midnight at or before now.
func claudePlanRenewalOnOrBefore(now time.Time, renewalDay int) time.Time {
	y, m, _ := now.Date()
	if this := claudePlanRenewalIn(y, m, renewalDay, now.Location()); !this.After(now) {
		return this
	}
	return claudePlanRenewalIn(y, m-1, renewalDay, now.Location())
}

// claudePlanRenewalAfter is the first renewal midnight strictly after t, so a
// month never ends on the instant it starts.
func claudePlanRenewalAfter(t time.Time, renewalDay int) time.Time {
	y, m, _ := t.Date()
	if this := claudePlanRenewalIn(y, m, renewalDay, t.Location()); this.After(t) {
		return this
	}
	return claudePlanRenewalIn(y, m+1, renewalDay, t.Location())
}

// claudePlanRenewalIn is the renewal midnight in the given calendar month, on
// its last day when the month is shorter than renewalDay.
func claudePlanRenewalIn(year int, month time.Month, renewalDay int, loc *time.Location) time.Time {
	day := planRenewalDay(renewalDay)
	if last := time.Date(year, month+1, 0, 0, 0, 0, 0, loc).Day(); day > last {
		day = last
	}
	return time.Date(year, month, day, 0, 0, 0, 0, loc)
}

// planRenewalDay falls back to the default for a day no month has.
func planRenewalDay(day int) int {
	if day < 1 || day > 31 {
		return ClaudePlanDefaultRenewalDay
	}
	return day
}

// claudePlanWeeksFromSamples folds the samples to one window per reset instant,
// oldest first, each ending at its last percentage.
func claudePlanWeeksFromSamples(samples []ClaudePlanSample) []ClaudePlanWeek {
	var weeks []ClaudePlanWeek
	for _, resetsAt := range claudePlanWindowInstants(samples) {
		window := claudePlanWindow(samples, resetsAt)
		if len(window) == 0 {
			continue
		}
		newest := window[len(window)-1]
		weeks = append(weeks, ClaudePlanWeek{
			StartAt:  newest.SevenDayResetsAt - claudePlanWeekSecs,
			ResetsAt: newest.SevenDayResetsAt,
			FinalPct: newest.SevenDay,
		})
	}
	return weeks
}

// claudePlanWindowInstants is the distinct window reset instants in the samples,
// ascending; readings within claudePlanWindowSlackSecs name one instant.
func claudePlanWindowInstants(samples []ClaudePlanSample) []int64 {
	var instants []int64
	for _, s := range samples {
		if s.SevenDayResetsAt <= 0 {
			continue
		}
		known := false
		for _, have := range instants {
			if claudePlanSameWindow(have, s.SevenDayResetsAt) {
				known = true
				break
			}
		}
		if !known {
			instants = append(instants, s.SevenDayResetsAt)
		}
	}
	sort.Slice(instants, func(i, j int) bool { return instants[i] < instants[j] })
	return instants
}

// claudePlanWeeks is the history the rollup reads: the recorded windows, the
// windows the samples name, and the window the newest reading is in. The daemon
// records the closed windows, so this only folds them in with the series.
//
// A window both name is closed at the larger figure, since within a window the
// percentage only rises.
//
// The returned error says the history could not be read; the weeks, still the
// best the poll can answer, are returned beside it.
func (r *ClaudePlanReader) claudePlanWeeks(samples []ClaudePlanSample, now time.Time) ([]ClaudePlanWeek, error) {
	history, readErr := r.readHistory()
	weeks := claudePlanWeeksFromSamples(samples)
	weeks = append(claudePlanCarriedWeeks(samples, weeks, history, now), weeks...)
	sort.SliceStable(weeks, func(i, j int) bool { return weeks[i].ResetsAt < weeks[j].ResetsAt })
	for _, w := range weeks {
		if i := claudePlanWeekIndex(history, w); i >= 0 {
			history[i].FinalPct = max(history[i].FinalPct, w.FinalPct)
			continue
		}
		if w.ResetsAt > now.Unix() {
			w.InProgress = true
		}
		history = append(history, w)
	}
	return history, readErr
}

// readHistory is the closeouts on record: the series-side file's and, when the
// reader reads another, the file at historyPath's, each window once. An error
// from either read is returned beside the rows the other gave.
func (r *ClaudePlanReader) readHistory() ([]ClaudePlanWeek, error) {
	history, err := readClaudePlanWeeks(r.seriesHistoryPath)
	if r.historyPath == r.seriesHistoryPath {
		return history, err
	}
	own, ownErr := readClaudePlanWeeks(r.historyPath)
	for _, w := range own {
		if !claudePlanHasWeek(history, w) {
			history = append(history, w)
		}
	}
	return history, errors.Join(err, ownErr)
}

// claudePlanCarriedWeeks are the windows the tail no longer names: each week
// between the newest one the samples name and the last week the history
// records, oldest first, when its reset has passed and the history stops short
// of it. Readings age out of the bounded tail read, so a poll that first meets a
// reset a week or more after its last one otherwise never closes the weeks in
// between and the month loses them (gt-qt4os).
//
// The carry reaches back no further than one week before the oldest reading the
// tail holds: an older window has no reading in the series at all, so it stays
// a gap rather than a closed week nothing measured. A week with no reading from
// before its reset is left a gap for the same reason: it is unmeasured, and is
// never recorded as 0%.
//
// An empty history carries nothing: with no recorded week there is no hole to
// fill, only a series that may have started inside the week.
func claudePlanCarriedWeeks(samples []ClaudePlanSample, weeks, history []ClaudePlanWeek, now time.Time) []ClaudePlanWeek {
	if len(weeks) == 0 || len(history) == 0 {
		return nil
	}
	var recorded int64
	for _, w := range history {
		recorded = max(recorded, w.ResetsAt)
	}
	oldest := samples[0].T
	for _, s := range samples {
		oldest = min(oldest, s.T)
	}
	floor := max(recorded, oldest-claudePlanWeekSecs)

	var carried []ClaudePlanWeek
	for resetsAt := weeks[len(weeks)-1].ResetsAt - claudePlanWeekSecs; resetsAt > floor; resetsAt -= claudePlanWeekSecs {
		if resetsAt > now.Unix() || claudePlanHasWeek(weeks, ClaudePlanWeek{ResetsAt: resetsAt}) {
			continue
		}
		pct, ok := claudePlanReadingAround(samples, resetsAt)
		if !ok {
			continue
		}
		carried = append(carried, ClaudePlanWeek{
			StartAt:  resetsAt - claudePlanWeekSecs,
			ResetsAt: resetsAt,
			FinalPct: pct,
		})
	}
	slices.Reverse(carried)
	return carried
}

// claudePlanReadingAround is the percentage of the newest reading at or before
// instant, the window's last reading, and true. When the tail holds no reading
// from before the reset, the last percentage is unknown and false comes back, so
// the caller records no week for it. A reading after the reset belongs to the
// next window, so it is never the carried week's.
func claudePlanReadingAround(samples []ClaudePlanSample, instant int64) (float64, bool) {
	var before *ClaudePlanSample
	for i := range samples {
		s := &samples[i]
		if s.T <= instant && (before == nil || s.T > before.T) {
			before = s
		}
	}
	if before == nil {
		return 0, false
	}
	return before.SevenDay, true
}

// claudePlanHasWeek reports whether weeks holds the window.
func claudePlanHasWeek(weeks []ClaudePlanWeek, w ClaudePlanWeek) bool {
	return claudePlanWeekIndex(weeks, w) >= 0
}

// claudePlanWeekIndex is the position of the window in weeks, or -1.
func claudePlanWeekIndex(weeks []ClaudePlanWeek, w ClaudePlanWeek) int {
	for i, have := range weeks {
		if claudePlanSameWindow(have.ResetsAt, w.ResetsAt) {
			return i
		}
	}
	return -1
}

// mergeClaudeWeeks folds the closed weeks into the history. A window the history
// lacks is added. A closed figure larger than the history's raises its row, since
// within a window the percentage only rises; an equal or smaller one leaves it.
// Windows are matched as the history matches them (claudePlanWeekIndex), and a
// matched row keeps the history's bounds. The history holds one row per window,
// as readClaudePlanWeeks leaves it; closed may repeat a window, and the result is
// still one row per window, oldest first. changed counts the windows added or
// raised, and a window added and then raised by a second closed row in the same
// call counts once. Neither input is modified.
func mergeClaudeWeeks(history, closed []ClaudePlanWeek) (merged []ClaudePlanWeek, changed int) {
	merged = slices.Clone(history)
	fromHistory := len(merged)
	for _, w := range closed {
		i := claudePlanWeekIndex(merged, w)
		switch {
		case i < 0:
			merged = append(merged, w)
			changed++
		case w.FinalPct > merged[i].FinalPct:
			merged[i].FinalPct = w.FinalPct
			if i < fromHistory {
				changed++
			}
		}
	}
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].ResetsAt < merged[j].ResetsAt })
	return merged, changed
}

// SaveClaudeWeeks records the closed weeks of the samples in the weekly history
// at path and returns how many rows it added or raised. A window is closed when
// its reset is at or before now. An open window is left out, and so is a window
// no reading names, since nothing measured it. The history is read and merged
// with mergeClaudeWeeks, and the file is rewritten only when the merge changed
// it, so an unchanged set writes nothing and makes no directory.
//
// A closed week whose figure is not finite is refused before the history is
// read. An unreadable history is refused before anything is written, so every
// error leaves the file at path as it was.
func SaveClaudeWeeks(path string, samples []ClaudePlanSample, now time.Time) (int, error) {
	var closed []ClaudePlanWeek
	for _, w := range claudePlanWeeksFromSamples(samples) {
		if w.ResetsAt > now.Unix() {
			continue
		}
		if math.IsNaN(w.FinalPct) || math.IsInf(w.FinalPct, 0) {
			return 0, fmt.Errorf("closed week reset at %d has a figure that is not finite", w.ResetsAt)
		}
		closed = append(closed, w)
	}
	history, err := readClaudePlanWeeks(path)
	if err != nil {
		return 0, err
	}
	merged, changed := mergeClaudeWeeks(history, closed)
	if changed == 0 {
		return 0, nil
	}
	var buf bytes.Buffer
	for _, w := range merged {
		// Every merged row is finite: the closed rows were checked above and the
		// history rows were decoded from JSON, which holds no NaN or Inf. So
		// Marshal cannot fail here, and a failure is a broken invariant, not a
		// write error that a caller could act on.
		line, err := json.Marshal(w)
		if err != nil {
			panic(fmt.Sprintf("claude plan week reset at %d: %v", w.ResetsAt, err))
		}
		buf.Write(append(line, '\n'))
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, err
	}
	if err := atomicfile.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		return 0, err
	}
	return changed, nil
}

// readClaudePlanWeeks decodes the whole history, skipping a row that will not
// parse or names no window. A second row for a window already read is skipped
// too, so two pollers that both recorded a closeout count it once.
func readClaudePlanWeeks(path string) ([]ClaudePlanWeek, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 4096), claudePlanMaxWeekLineBytes)
	var weeks []ClaudePlanWeek
	for sc.Scan() {
		var w ClaudePlanWeek
		if err := json.Unmarshal(sc.Bytes(), &w); err != nil || w.ResetsAt <= 0 || claudePlanHasWeek(weeks, w) {
			continue
		}
		weeks = append(weeks, w)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return weeks, nil
}

// claudePlanWeeksPath is the history beside the series at samplesPath.
func claudePlanWeeksPath(samplesPath string) string {
	return filepath.Join(filepath.Dir(samplesPath), claudePlanWeeksFile)
}
