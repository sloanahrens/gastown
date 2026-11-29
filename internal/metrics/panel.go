package metrics

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The panel's verdict for a target: earning replicated on the holdout, not-yet
// has too few positives to test, and no-signal tested and found nothing.
const (
	VerdictEarning  = "earning"
	VerdictNoSignal = "no-signal"
	VerdictNotYet   = "not-yet"
)

// panelSchema is the shape of the panel file. A changed field set is a new
// version, because the dashboard refuses a schema it does not know.
const panelSchema = 1

// MangoThinHoldout is the holdout count under which a box's rate is too narrow
// to read, so the dashboard marks the row thin.
const MangoThinHoldout = 50

// The reason a target is not-yet: too few positives in the training split to
// search at all, or none in the holdout to test a box on.
const (
	ReasonFewPositives       = "few_positives"
	ReasonNoHoldoutPositives = "no_holdout_positives"
)

// How much of a series the panel carries: a trend long enough to see and short
// enough that the page draws it at a glance.
const (
	panelWeeklyMax = 26
	panelEventsMax = 16
)

// panelDateLen is how many bytes a calendar day takes, which is the whole of a
// regime event's date and the day part of a target's last positive.
const panelDateLen = 10

// PanelWeek is one week of the panel's trend: the landings that week across
// every rig and the share rejected before they landed. Partial marks a week
// whose seven days are not over at the analysis's now, so the page draws its
// share as still moving; it is absent when the week is complete.
type PanelWeek struct {
	Week          string  `json:"week"`
	Landings      int     `json:"landings"`
	RejectedShare float64 `json:"rejected_share"`
	Partial       bool    `json:"partial,omitempty"`
}

// PanelEvent is one regime event the trend is marked with: the day the regime
// changed and what changed.
type PanelEvent struct {
	Date string `json:"date"`
	What string `json:"what"`
}

// PanelSpan is one side of the split's day range: the calendar day of its
// first and of its last landing. A side with no landing, or none whose
// landed_at names a day, is the zero span and writes no range.
type PanelSpan struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// empty reports whether the span names no day.
func (s PanelSpan) empty() bool { return s.From == "" && s.To == "" }

// PanelSplit is the day range each side of the analysis's split covered, so the
// page can date the figures every verdict rests on.
type PanelSplit struct {
	Train, Holdout PanelSpan
}

// PanelEras is the landings of each runtime era on each side of the split, so
// the page can say which regimes a verdict's train and holdout were drawn from.
// Unknown counts the landings whose landed_at names no instant, which sit on
// neither side, and Cuts describes the era cuts the split was made under.
type PanelEras struct {
	Train, Holdout map[string]int
	Unknown        int
	Cuts           string
}

// PanelMeta is the panel's context outside its targets: how many landings the
// analysis read, how many hours of snapshots it joined, the weekly series, the
// regime events, the runtime-era marks, the estimate bands, the columns the
// table lacked and the days the split covered. Weekly reads oldest first and
// BuildPanel keeps the newest of it. Events need no order from the caller:
// BuildPanel establishes the order it writes, so a caller may hand it all of
// history in any order.
type PanelMeta struct {
	Items         int
	SnapshotHours int
	Weekly        []PanelWeek
	Events        []PanelEvent
	// EraMarks are the trend's runtime-era marks, oldest first, as EraMarks
	// returns them. BuildPanel writes them as given; nil writes an empty list.
	EraMarks []PanelEvent
	// EstimateBands is the landings each estimate band took, narrowest first.
	EstimateBands []PanelBand
	// MissingColumns names the landings columns the analysis needed and the
	// table lacked, in the words the page draws, so the pane can say why a
	// target is not testable. Nil when the table carried every one.
	MissingColumns []string
	// Split is the day range each side of the split covered.
	Split PanelSplit
	// SplitEras counts each side of the split's landings by runtime era.
	SplitEras PanelEras
}

// Panel is the panel.json the dashboard reads. Its keys are the dashboard
// reader's contract (internal/dashboard/mango.go); a test compares the marshal
// of BuildPanel's output with internal/dashboard/testdata/mango_panel.json, so
// the two files stay one schema.
type Panel struct {
	SchemaVersion int    `json:"schema_version"`
	GeneratedAt   string `json:"generated_at"`
	Items         int    `json:"items"`
	SnapshotHours int    `json:"snapshot_hours"`
	// MissingColumns names the landings columns the analysis needed and the
	// table lacked, in the words the page draws, so the pane can say a target
	// is not testable for want of a column rather than for want of a pattern.
	// Absent when the table carried every one.
	MissingColumns []string `json:"missing_columns,omitempty"`
	// Train and Holdout are the day ranges the split cut, so the page can date
	// each verdict. Absent for a side with no dated landing.
	Train   *PanelSpan `json:"train,omitempty"`
	Holdout *PanelSpan `json:"holdout,omitempty"`
	// TrainEras and HoldoutEras count each side's landings by runtime era
	// (pre-sandbox, sandbox, pod), so each verdict names the regimes it was
	// measured across. Absent for a side with no landing.
	TrainEras   map[string]int `json:"train_eras,omitempty"`
	HoldoutEras map[string]int `json:"holdout_eras,omitempty"`
	// UnknownEras counts the landings whose landed_at names no instant; they sit
	// on neither side of the split. EraCuts names where each era cut came from.
	UnknownEras int          `json:"unknown_eras,omitempty"`
	EraCuts     string       `json:"era_cuts,omitempty"`
	Weekly      []PanelWeek  `json:"weekly"`
	Events      []PanelEvent `json:"events"`
	// EraMarks are the runtime-era marks the trend is drawn with, oldest first,
	// beside the regime events. It is a list, never null.
	EraMarks []PanelEvent `json:"era_marks"`
	// EstimateBands is the landings each estimate band took, narrowest first,
	// so the page can draw the estimate profile beside the verdicts. It is a
	// list, never null.
	EstimateBands []PanelBand   `json:"estimate_bands"`
	Targets       []PanelTarget `json:"targets"`
}

// PanelTarget is one target's line in the panel. A skipped target carries its
// name and positives with no box, because it was never run. The box's keys are
// pointers so a target without a box, or an interval with no rows behind it,
// stays absent rather than reading as a zero the dashboard would draw. Its
// conditions are absent the same way, so only a target whose box replicated
// carries them: a condition is a predictor, and a box that did not replicate
// predicts nothing.
type PanelTarget struct {
	Target           string           `json:"target"`
	Label            string           `json:"label"`
	Positives        int              `json:"positives"`
	Skipped          bool             `json:"skipped"`
	BestBox          string           `json:"best_box"`
	Conditions       []MangoCondition `json:"conditions,omitempty"`
	HoldoutPositives *int             `json:"holdout_positives,omitempty"`
	HoldoutN         int              `json:"holdout_n"`
	HoldoutRate      float64          `json:"holdout_rate"`
	CILow            *float64         `json:"ci_low,omitempty"`
	CIHigh           *float64         `json:"ci_high,omitempty"`
	Thin             *bool            `json:"thin,omitempty"`
	Baseline         float64          `json:"baseline"`
	Verdict          string           `json:"verdict"`
	Reason           string           `json:"reason,omitempty"`
	// LastPositive is the day the target's latest positive landed, so a target
	// too thin to check says how long it has been too thin; absent when the
	// split held no positive.
	LastPositive string `json:"last_positive,omitempty"`
}

// Verdict returns the panel's verdict for a target: not-yet while the training
// split holds fewer than minPositives positives or the holdout holds none,
// earning when at least one box replicated, and no-signal otherwise.
func Verdict(t TargetResult, minPositives int) string {
	if t.TrainPositives < minPositives || t.HoldoutPositives == 0 {
		return VerdictNotYet
	}
	if t.Replicating > 0 {
		return VerdictEarning
	}
	return VerdictNoSignal
}

// BuildPanel builds the panel for results in the order given, with each
// target's verdict from Verdict under MangoMinSupport, generated_at stamped
// from now in UTC, the newest of the meta's weekly series and events, and the
// meta's era marks and estimate bands, each a list even when empty.
func BuildPanel(results []TargetResult, meta PanelMeta, now time.Time) Panel {
	bands := meta.EstimateBands
	if bands == nil {
		bands = []PanelBand{}
	}
	marks := meta.EraMarks
	if marks == nil {
		marks = []PanelEvent{}
	}
	p := Panel{
		SchemaVersion:  panelSchema,
		GeneratedAt:    now.UTC().Format(time.RFC3339),
		Items:          meta.Items,
		SnapshotHours:  meta.SnapshotHours,
		MissingColumns: meta.MissingColumns,
		Weekly:         newest(meta.Weekly, panelWeeklyMax),
		Events:         newest(panelEventList(meta.Events), panelEventsMax),
		EraMarks:       marks,
		EstimateBands:  bands,
		Targets:        make([]PanelTarget, 0, len(results)),
	}
	if !meta.Split.Train.empty() {
		p.Train = &meta.Split.Train
	}
	if !meta.Split.Holdout.empty() {
		p.Holdout = &meta.Split.Holdout
	}
	p.TrainEras, p.HoldoutEras = meta.SplitEras.Train, meta.SplitEras.Holdout
	p.UnknownEras, p.EraCuts = meta.SplitEras.Unknown, meta.SplitEras.Cuts
	for _, t := range results {
		p.Targets = append(p.Targets, panelTarget(t))
	}
	return p
}

// panelNeededColumns are the landings columns the panel needs to ask which
// beads run long or are reworked, with the words the page draws them by. The
// analysis names each one the joined table lacks in the panel's footer, so a
// thin result reads as "the table cannot say" rather than as nothing there
// (review F8). Seat class and polecat minutes arrive with gt-gk99dq.
var panelNeededColumns = []struct {
	column, name string
}{
	{"seat_class", "seat class"},
	{"polecat_secs", "polecat minutes"},
}

// panelMissingColumns names each column in panelNeededColumns that header does
// not carry, in the page's words and in that order. A nil header names every
// one: a caller that handed no table has not shown a column to be present.
func panelMissingColumns(header []string) []string {
	have := make(map[string]bool, len(header))
	for _, c := range header {
		have[c] = true
	}
	var missing []string
	for _, need := range panelNeededColumns {
		if !have[need.column] {
			missing = append(missing, need.name)
		}
	}
	return missing
}

// panelSplit is the day range each side of a split covers. Its rows are ordered
// by landed_at, so the first and last row date each side; a row whose landed_at
// names no day leaves that side without a range rather than with half of one.
func panelSplit(train, holdout []Row) PanelSplit {
	return PanelSplit{Train: panelRowsSpan(train), Holdout: panelRowsSpan(holdout)}
}

// panelRowsSpan is the day range of rows already ordered by landed_at.
func panelRowsSpan(rows []Row) PanelSpan {
	if len(rows) == 0 {
		return PanelSpan{}
	}
	from, to := panelDay(rows[0]["landed_at"]), panelDay(rows[len(rows)-1]["landed_at"])
	if from == "" || to == "" {
		return PanelSpan{}
	}
	return PanelSpan{From: from, To: to}
}

// panelDay is the calendar day a landed_at timestamp names, empty when the text
// carries no day the page could place.
func panelDay(at string) string {
	day := panelDatePart(at)
	if _, err := time.Parse(regimeEventsDateLayout, day); err != nil {
		return ""
	}
	return day
}

// newest is the last keep items of a series read oldest first, and an empty list
// for a nil one: the page draws these keys as lists, never as null.
func newest[T any](items []T, keep int) []T {
	if items == nil {
		return []T{}
	}
	if len(items) > keep {
		return items[len(items)-keep:]
	}
	return items
}

// panelEventList is events as the panel may write them: each a calendar day in
// the writer's format and a non-empty what, oldest first, so the newest cap
// keeps the newest marks whatever order the caller handed them in. An event the
// page could not place is left out rather than written as a mark the reader must
// discard, and two events on one day keep the caller's order.
func panelEventList(events []PanelEvent) []PanelEvent {
	marks := make([]PanelEvent, 0, len(events))
	for _, event := range events {
		if _, err := time.Parse(regimeEventsDateLayout, event.Date); err != nil {
			continue
		}
		what := strings.TrimSpace(event.What)
		if what == "" {
			continue
		}
		marks = append(marks, PanelEvent{Date: event.Date, What: what})
	}
	sort.SliceStable(marks, func(i, j int) bool { return marks[i].Date < marks[j].Date })
	return marks
}

// panelTarget is one result as the panel writes it: the best box's holdout
// counts when the target was run, its conditions when the box replicated, and
// the target's own holdout rate as the baseline the box was measured against. A
// not-yet target names its reason, and a box carries its interval and whether
// its count is thin.
func panelTarget(t TargetResult) PanelTarget {
	out := PanelTarget{
		Target:    t.Target,
		Label:     panelLabel(t.Target),
		Positives: t.TrainPositives,
		Skipped:   t.TrainPositives < MangoMinSupport,
		Baseline:  fraction(t.HoldoutPositives, t.HoldoutN),
		Verdict:   Verdict(t, MangoMinSupport),
	}
	if out.Verdict == VerdictNotYet {
		out.Reason = notYetReason(t)
	}
	if t.LastPositiveAt != "" {
		out.LastPositive = panelLastPositive(t.LastPositiveAt)
	}
	if t.Best != nil && !out.Skipped {
		out.BestBox = t.Best.Box
		if t.Best.Replicates {
			out.Conditions = t.Conditions
		}
		out.HoldoutN = t.Best.N
		out.HoldoutRate = t.Best.Rate
		k, thin := t.Best.K, t.Best.N < MangoThinHoldout
		out.HoldoutPositives = &k
		out.Thin = &thin
		if low, high, ok := wilsonInterval(t.Best.K, t.Best.N); ok {
			out.CILow, out.CIHigh = &low, &high
		}
	}
	return out
}

// panelLastPositive is the day a target's latest positive landed: the date
// part of the ISO timestamp Prepared records, and "" when it records none.
func panelLastPositive(at string) string {
	return panelDatePart(at)
}

// panelDatePart is the date part of an ISO timestamp: the text itself when it
// is already no longer than a calendar day, and its first panelDateLen bytes
// otherwise.
func panelDatePart(at string) string {
	if len(at) <= panelDateLen {
		return at
	}
	return at[:panelDateLen]
}

// notYetReason names why a target is not-yet, as the writer derived it: the
// verdict is only not-yet when one of these two holds.
func notYetReason(t TargetResult) string {
	if t.TrainPositives < MangoMinSupport {
		return ReasonFewPositives
	}
	return ReasonNoHoldoutPositives
}

// panelLabel is the target's plain-words title. A target with no title shows
// its id, so a target added to mangoTargets still draws a row.
func panelLabel(target string) string {
	switch target {
	case "rejected_before_landing":
		return "Landings rejected before they land"
	case "reached_overrun_stop":
		return "Beads stopped by the overrun guard"
	}
	return target
}

// fraction is k/n, and 0 when n is zero.
func fraction(k, n int) float64 {
	if n == 0 {
		return 0
	}
	return float64(k) / float64(n)
}

// PublishAtomic replaces dir/name with data by writing a temporary file in dir
// and renaming it over the target, so a reader sees the old panel or the new
// one and never a partial write. A failed publish removes its temporary file.
func PublishAtomic(dir, name string, data []byte) error {
	path := filepath.Join(dir, name)
	f, err := os.CreateTemp(dir, "."+name+".tmp*")
	if err != nil {
		return fmt.Errorf("panel: temp file in %s: %w", dir, err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	fail := func(err error) error {
		_ = f.Close()
		return fmt.Errorf("panel: write %s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		return fail(err)
	}
	if err := f.Chmod(0o644); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("panel: write %s: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("panel: replace %s: %w", path, err)
	}
	return nil
}
