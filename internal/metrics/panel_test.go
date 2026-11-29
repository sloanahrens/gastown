package metrics

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// panelGoldenNow is the golden's generated_at, so comparing the built panel
// with the dashboard's file compares every byte.
var panelGoldenNow = time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)

// panelGoldenResults is the analysis the dashboard's golden panel records: one
// earning target, one with a box that does not replicate, and one skipped for
// too few training positives. Each box's K and N are what its rate is, and K
// stays within the target's own holdout positives. The analysis measures every
// boxed target's conditions, but the golden carries only the earning target's,
// in the box's own order: the no-signal target's box did not replicate, so the
// panel writes none, and the skipped target has none because it was never run.
// The two run targets record the day their last positive landed, and the
// skipped one records none, so the golden carries the key both present and
// absent.
func panelGoldenResults() []TargetResult {
	return []TargetResult{
		{
			Target: "rejected_before_landing", TrainN: 412, TrainPositives: 48,
			HoldoutN: 96, HoldoutPositives: 24, Boxes: 1, Replicating: 1,
			Best: &BoxCheck{Box: "model = opus and attempts in q4", N: 50, K: 21, Rate: 0.42, Baseline: 0.25, Replicates: true},
			Conditions: []MangoCondition{
				{Text: "model in {opus}", Share: 0.58, Narrows: true},
				{Text: "attempts in [3, 4]", Share: 0.41, Narrows: true},
			},
			LastPositiveAt: "2026-10-20T13:05:00Z",
		},
		{
			Target: "manual_rescue", TrainN: 412, TrainPositives: 37,
			HoldoutN: 100, HoldoutPositives: 9, Boxes: 2,
			Best: &BoxCheck{Box: "attempts in q3..q4 and files_touched = none", N: 49, K: 5, Rate: 5.0 / 49.0, Baseline: 0.09},
			Conditions: []MangoCondition{
				{Text: "attempts in [3, 4]", Share: 0.35, Narrows: true},
				{Text: "files_touched in {none}", Share: 0.94},
			},
			LastPositiveAt: "2026-10-21T09:30:00Z",
		},
		{
			Target: "reached_overrun_stop", TrainN: 412, TrainPositives: 12,
			HoldoutN: 100, HoldoutPositives: 3,
		},
	}
}

// panelGoldenMeta is the context the golden panel records: the coverage, the
// trend, the regime events, the runtime-era marks, the estimate bands, the
// columns the table lacked and the days the split covered, beside the targets.
// The trend's newest week is partial, so the golden carries that key present
// there and, by omitempty, absent on the week before it.
func panelGoldenMeta() PanelMeta {
	return PanelMeta{
		Items:         412,
		SnapshotHours: 168,
		Weekly: []PanelWeek{
			{Week: "2026-10-05", Landings: 27, RejectedShare: 0.25},
			{Week: "2026-10-12", Landings: 34, RejectedShare: 0.125, Partial: true},
		},
		Events: []PanelEvent{
			{Date: "2026-10-10", What: "flash seats replaced by Sonnet seats"},
		},
		EraMarks: []PanelEvent{
			{Date: "2026-10-29", What: "runtime era: sandbox"},
			{Date: "2026-11-10", What: "runtime era: pod"},
		},
		EstimateBands: []PanelBand{
			{Band: "6 min or under", Landings: 18, RejectedShare: 0.25, Thin: true},
			{Band: "6 to 8", Landings: 34, RejectedShare: 0.125, OverrunShare: 0.0625},
			{Band: "8 to 10", Landings: 52, RejectedShare: 0.5, OverrunShare: 0.125},
			{Band: "10 to 12", Landings: 41, RejectedShare: 0.75, OverrunShare: 0.25},
			{Band: "over 12", Landings: 27, RejectedShare: 0.375, OverrunShare: 0.125, Thin: true},
		},
		MissingColumns: []string{"seat class", "polecat minutes"},
		Split: PanelSplit{
			Train:   PanelSpan{From: "2026-09-05", To: "2026-10-17"},
			Holdout: PanelSpan{From: "2026-10-17", To: "2026-10-24"},
		},
	}
}

// TestVerdict is the verdict rule: a target is not-yet while either split has
// too few positives, earning when one box replicated, and no-signal when boxes
// were tested and none did.
func TestVerdict(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		target       TargetResult
		minPositives int
		want         string
	}{
		{"too few train positives", TargetResult{TrainPositives: 29, HoldoutPositives: 10, Replicating: 1}, 30, VerdictNotYet},
		{"no holdout positives", TargetResult{TrainPositives: 40, HoldoutPositives: 0, Replicating: 1}, 30, VerdictNotYet},
		{"one replicating box", TargetResult{TrainPositives: 40, HoldoutPositives: 5, Boxes: 2, Replicating: 1}, 30, VerdictEarning},
		{"boxes but none replicate", TargetResult{TrainPositives: 40, HoldoutPositives: 5, Boxes: 3}, 30, VerdictNoSignal},
		{"no boxes with enough positives", TargetResult{TrainPositives: 40, HoldoutPositives: 5}, 30, VerdictNoSignal},
		{"the caller's minimum decides", TargetResult{TrainPositives: 12, HoldoutPositives: 5, Replicating: 1}, 10, VerdictEarning},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := Verdict(tc.target, tc.minPositives); got != tc.want {
				t.Errorf("Verdict(%+v, %d) = %q, want %q", tc.target, tc.minPositives, got, tc.want)
			}
		})
	}
}

// TestBuildPanelMatchesTheDashboardGolden builds the panel the dashboard's
// testdata file records and requires the same bytes: the writer and the reader
// share one schema file rather than two copies that can drift.
func TestBuildPanelMatchesTheDashboardGolden(t *testing.T) {
	t.Parallel()

	want, err := os.ReadFile(filepath.Join("..", "dashboard", "testdata", "mango_panel.json"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(BuildPanel(panelGoldenResults(), panelGoldenMeta(), panelGoldenNow), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if string(got) != string(want) {
		t.Errorf("the built panel differs from the dashboard's golden:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

// TestBuildPanelMarksATargetSkippedForTooFewPositives keeps a target with fewer
// than MangoMinSupport training positives in the panel as not-yet with no box:
// it was skipped, not tested and found wanting.
func TestBuildPanelMarksATargetSkippedForTooFewPositives(t *testing.T) {
	t.Parallel()

	skipped := TargetResult{
		Target: "reached_overrun_stop", TrainPositives: 12, HoldoutN: 100, HoldoutPositives: 3,
		Best: &BoxCheck{Box: "a box it cannot have", N: 40, Rate: 0.5},
	}
	p := BuildPanel([]TargetResult{skipped}, PanelMeta{}, panelGoldenNow)
	if len(p.Targets) != 1 {
		t.Fatalf("%d targets, want 1", len(p.Targets))
	}
	got := p.Targets[0]
	want := PanelTarget{
		Target: "reached_overrun_stop", Label: "Beads stopped by the overrun guard",
		Positives: 12, Skipped: true, Baseline: 0.03, Verdict: VerdictNotYet, Reason: ReasonFewPositives,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("a skipped target writes %+v, want %+v", got, want)
	}
}

// TestPanelLabel is the plain-words title per target, and the id for a target
// the panel has no title for.
func TestPanelLabel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		target string
		want   string
	}{
		{"rejected_before_landing", "Landings rejected before they land"},
		{"reached_overrun_stop", "Beads stopped by the overrun guard"},
		{"a_future_target", "a_future_target"},
	}
	for _, tc := range tests {
		t.Run(tc.target, func(t *testing.T) {
			t.Parallel()
			if got := panelLabel(tc.target); got != tc.want {
				t.Errorf("panelLabel(%q) = %q, want %q", tc.target, got, tc.want)
			}
		})
	}
}

// TestPanelTargetThin is the thin flag's boundary: a box under MangoThinHoldout
// holdout rows is thin, and one at the constant is not.
func TestPanelTargetThin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		n    int
		want bool
	}{
		{"one under the boundary", MangoThinHoldout - 1, true},
		{"at the boundary", MangoThinHoldout, false},
		{"one over the boundary", MangoThinHoldout + 1, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := panelTarget(TargetResult{
				Target: "manual_rescue", TrainPositives: 40, HoldoutN: 100, HoldoutPositives: 10,
				Best: &BoxCheck{Box: "a box", N: tc.n, K: 1, Rate: fraction(1, tc.n)},
			})
			if got.Thin == nil {
				t.Fatal("a target with a box writes no thin flag")
			}
			if *got.Thin != tc.want {
				t.Errorf("thin for N=%d is %v, want %v", tc.n, *got.Thin, tc.want)
			}
		})
	}
}

// TestPanelTargetReason names why a target is not-yet, and writes no reason for
// a target whose verdict was reached.
func TestPanelTargetReason(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		target TargetResult
		want   string
	}{
		{"too few training positives", TargetResult{Target: "reached_overrun_stop", TrainPositives: MangoMinSupport - 1, HoldoutN: 100, HoldoutPositives: 5}, ReasonFewPositives},
		{"no holdout positives", TargetResult{Target: "manual_rescue", TrainPositives: MangoMinSupport, HoldoutN: 100}, ReasonNoHoldoutPositives},
		{"earning", TargetResult{Target: "rejected_before_landing", TrainPositives: 40, HoldoutN: 100, HoldoutPositives: 10, Replicating: 1}, ""},
		{"no-signal", TargetResult{Target: "manual_rescue", TrainPositives: 40, HoldoutN: 100, HoldoutPositives: 10, Boxes: 1}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := panelTarget(tc.target); got.Reason != tc.want {
				t.Errorf("reason for %+v = %q, want %q", tc.target, got.Reason, tc.want)
			}
		})
	}
}

// TestPanelTargetLastPositive writes the day the target's latest positive
// landed, in the timestamp's own date, and writes no key for a split that held
// no positive.
func TestPanelTargetLastPositive(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		at   string
		want string
	}{
		{"a UTC timestamp writes its day", "2026-10-20T13:05:00Z", "2026-10-20"},
		{"a timestamp's own offset decides the day", "2026-10-20T23:30:00+09:00", "2026-10-20"},
		{"no positive writes no key", "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := panelTarget(TargetResult{
				Target: "rejected_before_landing", TrainPositives: 40, HoldoutN: 100,
				HoldoutPositives: 10, LastPositiveAt: tc.at,
			})
			if got.LastPositive != tc.want {
				t.Errorf("last positive of %q = %q, want %q", tc.at, got.LastPositive, tc.want)
			}
		})
	}
}

// TestPanelMissingColumns names the landings columns the analysis needs and
// the table lacks, in the page's words, and names none when the table carries
// them all: the footer's missing-columns line appears only for a column that is
// actually absent (review F8).
func TestPanelMissingColumns(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		header []string
		want   []string
	}{
		{"a table with neither column", []string{"bead", "rig", "landed_at"}, []string{"seat class", "polecat minutes"}},
		{"only the seat class", []string{"bead", "seat_class"}, []string{"polecat minutes"}},
		{"only the polecat minutes", []string{"bead", "polecat_secs"}, []string{"seat class"}},
		{"every column present", []string{"bead", "seat_class", "polecat_secs"}, nil},
		{"no table handed over", nil, []string{"seat class", "polecat minutes"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := panelMissingColumns(tc.header); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("panelMissingColumns(%v) = %v, want %v", tc.header, got, tc.want)
			}
		})
	}
}

// TestPanelDayNamesOnlyAPlacedDay reads the calendar day out of a landed_at
// timestamp. Text the page cannot place as a day, such as a month that does not
// exist, names no day rather than a made-up one.
func TestPanelDayNamesOnlyAPlacedDay(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		at   string
		want string
	}{
		{name: "an ISO timestamp names its day", at: "2026-10-17T08:00:00Z", want: "2026-10-17"},
		{name: "a bare day is its own day", at: "2026-10-17", want: "2026-10-17"},
		{name: "an empty timestamp names no day", at: "", want: ""},
		{name: "text that is not a date names no day", at: "not-a-date", want: ""},
		{name: "a month that does not exist names no day", at: "2026-13-01T00:00:00Z", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := panelDay(tc.at); got != tc.want {
				t.Errorf("panelDay(%q) = %q, want %q", tc.at, got, tc.want)
			}
		})
	}
}

// TestPanelSplitDatesEachSide reads the first and last day of each side from
// rows already ordered by landed_at. A side with no row, or one whose edge row
// names no calendar day, gets no range rather than half of one.
func TestPanelSplitDatesEachSide(t *testing.T) {
	t.Parallel()

	rows := func(days ...string) []Row {
		out := make([]Row, 0, len(days))
		for _, day := range days {
			out = append(out, Row{"landed_at": day})
		}
		return out
	}
	tests := []struct {
		name           string
		train, holdout []Row
		want           PanelSplit
	}{
		{
			name:    "both sides dated",
			train:   rows("2026-09-05T10:00:00Z", "2026-10-17T08:00:00Z"),
			holdout: rows("2026-10-17T09:00:00Z", "2026-10-24T12:00:00Z"),
			want: PanelSplit{
				Train:   PanelSpan{From: "2026-09-05", To: "2026-10-17"},
				Holdout: PanelSpan{From: "2026-10-17", To: "2026-10-24"},
			},
		},
		{
			name:  "a lone row dates both ends",
			train: rows("2026-10-01T00:00:00Z"),
			want:  PanelSplit{Train: PanelSpan{From: "2026-10-01", To: "2026-10-01"}},
		},
		{
			name:    "an empty side has no range",
			holdout: rows("2026-10-01T00:00:00Z"),
			want:    PanelSplit{Holdout: PanelSpan{From: "2026-10-01", To: "2026-10-01"}},
		},
		{
			name:    "an edge row with no day dates nothing",
			train:   rows("", "2026-10-17T08:00:00Z"),
			holdout: rows("2026-10-17T09:00:00Z"),
			want:    PanelSplit{Holdout: PanelSpan{From: "2026-10-17", To: "2026-10-17"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := panelSplit(tc.train, tc.holdout); got != tc.want {
				t.Errorf("panelSplit = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestBuildPanelWritesTheFooterFacts writes the split's ranges and the missing
// columns as additive keys, and leaves each out when there is nothing to say: a
// panel of a table with every column and a split with no dated row carries no
// missing_columns, train or holdout key.
func TestBuildPanelWritesTheFooterFacts(t *testing.T) {
	t.Parallel()

	raw, err := json.Marshal(BuildPanel(nil, PanelMeta{}, panelGoldenNow))
	if err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{`"missing_columns"`, `"train"`, `"holdout"`} {
		if bytes.Contains(raw, []byte(absent)) {
			t.Errorf("a panel with no footer facts writes %s: %s", absent, raw)
		}
	}

	withFacts, err := json.Marshal(BuildPanel(nil, PanelMeta{
		MissingColumns: []string{"seat class"},
		Split:          PanelSplit{Train: PanelSpan{From: "2026-09-05", To: "2026-10-17"}},
	}, panelGoldenNow))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"missing_columns":["seat class"]`, `"train":{"from":"2026-09-05","to":"2026-10-17"}`} {
		if !bytes.Contains(withFacts, []byte(want)) {
			t.Errorf("a panel with one side split writes no %s: %s", want, withFacts)
		}
	}
	if bytes.Contains(withFacts, []byte(`"holdout"`)) {
		t.Errorf("a panel whose holdout holds no dated row writes a holdout key: %s", withFacts)
	}
}

// TestBuildPanelCapsTheSeriesAtTheNewest keeps the newest of a trend longer
// than the panel's cap: the oldest weeks and events fall off the front.
func TestBuildPanelCapsTheSeriesAtTheNewest(t *testing.T) {
	t.Parallel()

	weekly := make([]PanelWeek, panelWeeklyMax+1)
	for i := range weekly {
		weekly[i] = PanelWeek{
			Week:          fmt.Sprintf("2026-%02d-%02d", 1+i/4, 1+i%4*7),
			Landings:      i,
			RejectedShare: float64(i) / 100,
		}
	}
	events := make([]PanelEvent, panelEventsMax+1)
	for i := range events {
		events[i] = PanelEvent{Date: fmt.Sprintf("2026-10-%02d", i+1), What: fmt.Sprintf("change %d", i)}
	}

	p := BuildPanel(nil, PanelMeta{Weekly: weekly, Events: events}, panelGoldenNow)
	if len(p.Weekly) != panelWeeklyMax {
		t.Fatalf("%d weekly rows, want %d", len(p.Weekly), panelWeeklyMax)
	}
	if first, last := p.Weekly[0], p.Weekly[len(p.Weekly)-1]; first.Week != weekly[1].Week || last.Week != weekly[len(weekly)-1].Week {
		t.Errorf("weekly keeps %s..%s, want %s..%s", first.Week, last.Week, weekly[1].Week, weekly[len(weekly)-1].Week)
	}
	if len(p.Events) != panelEventsMax {
		t.Fatalf("%d events, want %d", len(p.Events), panelEventsMax)
	}
	if first, last := p.Events[0], p.Events[len(p.Events)-1]; first.Date != events[1].Date || last.Date != events[len(events)-1].Date {
		t.Errorf("events keep %s..%s, want %s..%s", first.Date, last.Date, events[1].Date, events[len(events)-1].Date)
	}
}

// TestBuildPanelOrdersAndValidatesTheEvents hands BuildPanel the marks a
// hand-built meta could carry: only the calendar days with text are written,
// trimmed and oldest first, so neither the newest cap nor the drawing depends
// on the order or the care of whoever built the meta.
func TestBuildPanelOrdersAndValidatesTheEvents(t *testing.T) {
	t.Parallel()

	got := BuildPanel(nil, PanelMeta{Events: []PanelEvent{
		{Date: "2026-10-10", What: "  sonnet seats replaced flash seats  "},
		{Date: "2026-10-32", What: "a day that does not exist"},
		{Date: "2026-09-28", What: "gate raised"},
		{Date: "2026-1-5", What: "a day the page cannot place"},
		{Date: "2026-10-12", What: "   "},
		{Date: "", What: "no date at all"},
	}}, panelGoldenNow).Events
	want := []PanelEvent{
		{Date: "2026-09-28", What: "gate raised"},
		{Date: "2026-10-10", What: "sonnet seats replaced flash seats"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("panel events = %+v, want the valid ones trimmed, oldest first: %+v", got, want)
	}
}

// TestBuildPanelCapsTheNewestEventsFromAnyOrder is the cap after the panel's own
// ordering: a caller may hand the events newest first and the panel still keeps
// the sixteen latest days.
func TestBuildPanelCapsTheNewestEventsFromAnyOrder(t *testing.T) {
	t.Parallel()

	events := make([]PanelEvent, panelEventsMax+1)
	for i := range events {
		events[i] = PanelEvent{Date: fmt.Sprintf("2026-09-%02d", panelEventsMax+1-i), What: "a change"}
	}
	got := BuildPanel(nil, PanelMeta{Events: events}, panelGoldenNow).Events
	if len(got) != panelEventsMax {
		t.Fatalf("%d events, want %d", len(got), panelEventsMax)
	}
	if first, last := got[0].Date, got[len(got)-1].Date; first != "2026-09-02" || last != "2026-09-17" {
		t.Errorf("events keep %s..%s, want 2026-09-02..2026-09-17", first, last)
	}
}

// TestBuildPanelWritesTheSeriesAsLists writes an empty weekly series and an
// empty event list as [], so the page draws a list rather than a null.
func TestBuildPanelWritesTheSeriesAsLists(t *testing.T) {
	t.Parallel()

	got, err := json.Marshal(BuildPanel(nil, PanelMeta{}, panelGoldenNow))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"weekly":[]`, `"events":[]`} {
		if !bytes.Contains(got, []byte(want)) {
			t.Errorf("a panel with no series writes %s, want it to contain %s", got, want)
		}
	}
}

// TestBuildPanelWritesNoEraMarksAsAList writes a panel with no runtime-era
// marks an empty list, so the page draws era_marks as a list and never as a
// null.
func TestBuildPanelWritesNoEraMarksAsAList(t *testing.T) {
	t.Parallel()

	got, err := json.Marshal(BuildPanel(nil, PanelMeta{}, panelGoldenNow))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(got, []byte(`"era_marks":[]`)) {
		t.Errorf("a panel with no era marks writes no empty era_marks list: %s", got)
	}
}

// TestBuildPanelWritesNoBandsAsAList writes a panel with no estimate bands an
// empty list, so the page draws estimate_bands as a list and never as a null.
func TestBuildPanelWritesNoBandsAsAList(t *testing.T) {
	t.Parallel()

	got, err := json.Marshal(BuildPanel(nil, PanelMeta{}, panelGoldenNow))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(got, []byte(`"estimate_bands":[]`)) {
		t.Errorf("a panel with no bands writes no empty estimate_bands list: %s", got)
	}
}

// TestPanelTargetBoxKeys writes the best box's positives, its interval and its
// thin flag, and leaves the interval absent when the box matched no holdout
// rows and there is nothing to estimate.
func TestPanelTargetBoxKeys(t *testing.T) {
	t.Parallel()

	box := func(n, k int) *BoxCheck {
		return &BoxCheck{Box: "a box", N: n, K: k, Rate: fraction(k, n)}
	}
	withRows := panelTarget(TargetResult{
		Target: "manual_rescue", TrainPositives: 40, HoldoutN: 100, HoldoutPositives: 10,
		Best: box(36, 15),
	})
	if withRows.HoldoutPositives == nil || *withRows.HoldoutPositives != 15 {
		t.Errorf("holdout positives = %v, want 15", withRows.HoldoutPositives)
	}
	wantLow, wantHigh, ok := wilsonInterval(15, 36)
	if !ok {
		t.Fatal("wilsonInterval(15, 36) has no interval")
	}
	if withRows.CILow == nil || withRows.CIHigh == nil {
		t.Fatal("a box with holdout rows writes no interval")
	}
	if *withRows.CILow != wantLow || *withRows.CIHigh != wantHigh {
		t.Errorf("interval = %v..%v, want %v..%v", *withRows.CILow, *withRows.CIHigh, wantLow, wantHigh)
	}

	noRows := panelTarget(TargetResult{
		Target: "manual_rescue", TrainPositives: 40, HoldoutN: 100, HoldoutPositives: 10,
		Best: box(0, 0),
	})
	if noRows.CILow != nil || noRows.CIHigh != nil {
		t.Errorf("a box with no holdout rows writes the interval %v..%v, want none", noRows.CILow, noRows.CIHigh)
	}
}

// TestPanelTargetConditions writes the best box's conditions from the measured
// result when that box replicated, and writes none for a target with no box,
// one skipped before it was run, or a box that did not replicate.
func TestPanelTargetConditions(t *testing.T) {
	t.Parallel()

	conditions := []MangoCondition{{Text: "priority in [1, 2]", Share: 0.6, Narrows: true}}
	boxed := panelTarget(TargetResult{
		Target: "rejected_before_landing", TrainPositives: 40, HoldoutN: 100, HoldoutPositives: 10,
		Best:       &BoxCheck{Box: "a box", N: 40, K: 8, Rate: 0.2, Replicates: true},
		Conditions: conditions,
	})
	if !reflect.DeepEqual(boxed.Conditions, conditions) {
		t.Errorf("a replicating box writes conditions %+v, want %+v", boxed.Conditions, conditions)
	}

	tests := []struct {
		name   string
		target TargetResult
	}{
		{"no best box", TargetResult{Target: "rejected_before_landing", TrainPositives: 40, HoldoutN: 100, HoldoutPositives: 10}},
		{"box does not replicate", TargetResult{
			Target: "manual_rescue", TrainPositives: 40, HoldoutN: 100, HoldoutPositives: 10,
			Best:       &BoxCheck{Box: "a box", N: 40, K: 8, Rate: 0.2},
			Conditions: conditions,
		}},
		{"skipped", TargetResult{
			Target: "reached_overrun_stop", TrainPositives: MangoMinSupport - 1, HoldoutN: 100, HoldoutPositives: 10,
			Best:       &BoxCheck{Box: "a box", N: 40, K: 8, Rate: 0.2, Replicates: true},
			Conditions: conditions,
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := panelTarget(tc.target); got.Conditions != nil {
				t.Errorf("conditions = %+v, want none", got.Conditions)
			}
		})
	}
}

// TestPublishAtomicReplacesTheFileAndLeavesNoTemp writes, then replaces, a
// file and requires the second content in the one file the directory holds:
// the rename is what makes a reader see a whole panel.
func TestPublishAtomicReplacesTheFileAndLeavesNoTemp(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, data := range []string{"first", "second"} {
		if err := PublishAtomic(dir, "panel.json", []byte(data)); err != nil {
			t.Fatalf("publish %q: %v", data, err)
		}
		got, err := os.ReadFile(filepath.Join(dir, "panel.json"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != data {
			t.Errorf("panel.json holds %q, want %q", got, data)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "panel.json" {
		t.Errorf("the directory holds %v, want only panel.json", entries)
	}
}

// TestPublishAtomicFailsWithoutLeavingATempFile covers the two ways a publish
// stops short: a directory that cannot hold the temporary file and a target
// that cannot be renamed over. Neither leaves a temporary file behind.
func TestPublishAtomicFailsWithoutLeavingATempFile(t *testing.T) {
	t.Parallel()

	t.Run("no such directory", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "missing")
		if err := PublishAtomic(dir, "panel.json", []byte("x")); err == nil {
			t.Fatal("publishing into a missing directory succeeded")
		}
	})

	t.Run("target is a directory", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "panel.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := PublishAtomic(dir, "panel.json", []byte("x")); err == nil {
			t.Fatal("replacing a directory succeeded")
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "panel.json" {
			t.Errorf("a failed publish left %v, want only panel.json", entries)
		}
	})
}
