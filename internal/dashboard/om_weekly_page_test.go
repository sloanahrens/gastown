package dashboard

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

// omWeeklyDraw runs omWeeklyTrend over the panel and appends the block it
// returns under #om, so the trend helpers read its parts back.
func omWeeklyDraw(t *testing.T, dom *pageDOM, m any) bool {
	t.Helper()

	v, err := dom.vm.RunString(`(() => {
		const b = omWeeklyTrend(` + mustJSONString(t, m) + `);
		if (b) __byId["om"].append(b);
		return Boolean(b);
	})()`)
	if err != nil {
		t.Fatalf("drawing the om weekly trend: %v", err)
	}
	return v.ToBoolean()
}

// The om trend draws the rejected share as a line with a dot and its percent at
// each week, the week's date and landings under the dot, each dot's title naming
// the week and its landings, the labeled 10% and 20% gridlines, and the heading.
func TestOMWeeklyTrendDrawsTheLineDotsAndLabels(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	m := mangoPageState(MangoFresh, "fresh")
	m["weekly"] = []map[string]any{
		mangoPageWeek("2026-10-05", 27, 0.25),
		mangoPageWeek("2026-10-12", 34, 0.125),
		mangoPageWeek("2026-10-19", 21, 0.30),
	}
	if !omWeeklyDraw(t, dom, m) {
		t.Fatal("omWeeklyTrend drew no block for a fresh panel with three weeks")
	}
	if got := mangoTexts(t, dom, "mgthead"); len(got) != 1 || got[0] != "Rejected before landing, by week" {
		t.Errorf("the heading reads %q, want the trend's heading", got)
	}
	if lines := mangoAttrs(t, dom, "mgtline", "points"); len(lines) != 1 || len(strings.Fields(lines[0])) != 3 {
		t.Errorf("the line is drawn as %v, want one line through three weeks", lines)
	}
	if got := mangoAttrs(t, dom, "mgtdot", "cx"); len(got) != 3 {
		t.Errorf("the trend draws %d dots, want one per week", len(got))
	}
	pcts := strings.Join(mangoTexts(t, dom, "mgtpct"), "|")
	for _, want := range []string{"25.0%", "12.5%", "30.0%"} {
		if !strings.Contains(pcts, want) {
			t.Errorf("the point labels %q have no %q", pcts, want)
		}
	}
	if got := mangoAttrs(t, dom, "mgchart", "viewBox"); len(got) != 1 || got[0] != "0 0 700 184" {
		t.Errorf("the chart's viewBox reads %q, want one row taller than the plot's 170 for the count line", got)
	}
	if got := strings.Join(mangoTexts(t, dom, "mgtwk"), "|"); got != "10-05|10-12|10-19" {
		t.Errorf("the week dates read %q, want each week's MM-DD", got)
	}
	if got := strings.Join(mangoTexts(t, dom, "mgtwkn"), "|"); got != "(27)|(34)|(21)" {
		t.Errorf("the week counts read %q, want each week's landings in parentheses", got)
	}
	if got := strings.Join(mangoTexts(t, dom, "mgtdot"), "|"); got != "wk of 10-05: 27 landings|wk of 10-12: 34 landings|wk of 10-19: 21 landings" {
		t.Errorf("the dots' titles read %q, want the week and its landings on each", got)
	}
	if got := strings.Join(mangoTexts(t, dom, "mgtytick"), "|"); got != "10%|20%" {
		t.Errorf("the gridline labels read %q, want the 10%% and 20%% marks", got)
	}
}

// A partial week is drawn as a hollow dot whose title says partial; a complete
// week beside it keeps a filled dot and no such title. Drawing the partial week
// filled fails the fill row.
func TestOMWeeklyTrendDrawsThePartialWeekHollowAndLabelled(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	m := mangoPageState(MangoFresh, "fresh")
	partial := mangoPageWeek("2026-10-12", 34, 0.125)
	partial["partial"] = true
	m["weekly"] = []map[string]any{mangoPageWeek("2026-10-05", 27, 0.25), partial}
	if !omWeeklyDraw(t, dom, m) {
		t.Fatal("omWeeklyTrend drew no block for two weeks")
	}
	if got := mangoAttrs(t, dom, "mgtpartial", "fill"); len(got) != 1 || got[0] != "none" {
		t.Errorf("the partial week's dot is filled %q, want a hollow dot (fill none)", got)
	}
	if got := mangoAttrs(t, dom, "mgtpartial", "stroke"); len(got) != 1 || got[0] != "var(--teal)" {
		t.Errorf("the partial week's dot is stroked %q, want the line's teal outline", got)
	}
	if fills := mangoAttrs(t, dom, "mgtdot", "fill"); len(fills) != 2 || fills[0] != "var(--teal)" {
		t.Errorf("the complete week's dot is filled %v, want the solid teal dot", fills)
	}
	if got := strings.Join(mangoTexts(t, dom, "mgtwk"), "|"); got != "10-05|10-12" {
		t.Errorf("the week dates read %q, want the partial week's date with no partial label", got)
	}
	if got := strings.Join(mangoTexts(t, dom, "mgtdot"), "|"); got != "wk of 10-05: 27 landings|wk of 10-12: 34 landings, partial" {
		t.Errorf("the dots' titles read %q, want only the partial week's title to say partial", got)
	}
}

// Twenty weeks are too many to label at every dot, so the date labels thin to
// every k-th week back from the newest. Every two drawn dates stand at least 44
// units apart, the newest week is labeled, and every week keeps its dot.
// Drawing a label under every week fails the spacing check.
func TestOMWeeklyTrendThinsCrowdedWeekLabels(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	weeks := make([]map[string]any, 0, 20)
	for i := 0; i < 20; i++ {
		weeks = append(weeks, mangoPageWeek(start.AddDate(0, 0, 7*i).Format("2006-01-02"), 10+i, 0.10))
	}
	dom := newPageDOM(t)
	m := mangoPageState(MangoFresh, "fresh")
	m["weekly"] = weeks
	if !omWeeklyDraw(t, dom, m) {
		t.Fatal("omWeeklyTrend drew no block for a fresh panel with twenty weeks")
	}
	if got := mangoAttrs(t, dom, "mgtdot", "cx"); len(got) != 20 {
		t.Errorf("the trend draws %d dots for twenty weeks, want every week's dot", len(got))
	}
	dates := mangoTexts(t, dom, "mgtwk")
	xs := mangoAttrs(t, dom, "mgtwk", "x")
	if len(dates) < 2 || len(xs) != len(dates) {
		t.Fatalf("the trend draws %d week dates for twenty weeks, want a thinned set of at least two", len(dates))
	}
	if newest := start.AddDate(0, 0, 7*19).Format("01-02"); dates[len(dates)-1] != newest {
		t.Errorf("the last date drawn reads %q, want the newest week %q", dates[len(dates)-1], newest)
	}
	for i := 0; i < len(xs); i++ {
		for j := i + 1; j < len(xs); j++ {
			if gap := math.Abs(mustFloat(t, xs[i]) - mustFloat(t, xs[j])); gap < 44 {
				t.Errorf("the week dates %q and %q stand %.1f units apart, want at least 44", dates[i], dates[j], gap)
			}
		}
	}
}

// Under two placeable weeks the block carries the saying and no chart.
func TestOMWeeklyTrendSaysNoWeeklySeriesYet(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		weekly any
	}{
		{"no weekly key", nil},
		{"one week", []map[string]any{mangoPageWeek("2026-10-05", 27, 0.25)}},
		{"a week with no share", []map[string]any{mangoPageWeek("2026-10-05", 27, 0.25), {"week": "2026-10-12", "landings": 34}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dom := newPageDOM(t)
			m := mangoPageState(MangoFresh, "fresh")
			if tc.weekly != nil {
				m["weekly"] = tc.weekly
			}
			if !omWeeklyDraw(t, dom, m) {
				t.Fatal("omWeeklyTrend drew no block")
			}
			if got := mangoTexts(t, dom, "mgthead"); len(got) != 1 || got[0] != "no weekly series yet" {
				t.Errorf("the heading reads %q, want %q", got, "no weekly series yet")
			}
			if got := mangoElements(t, dom, "mgchart"); len(got) != 0 {
				t.Errorf("the block draws %d charts under two weeks, want none", len(got))
			}
		})
	}
}

// A missing, errored or absent panel has no series to draw.
func TestOMWeeklyTrendDrawsNothingForAMissingOrErroredPanel(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		m    any
	}{
		{"no panel", nil},
		{"missing panel", mangoPageState(MangoMissing, "no panel")},
		{"errored panel", mangoPageState(MangoError, "the panel is not valid JSON")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dom := newPageDOM(t)
			if omWeeklyDraw(t, dom, tc.m) {
				t.Error("omWeeklyTrend drew a block for a panel with no series")
			}
			if kids := dom.element(t, "om").Kids; kids != 0 {
				t.Errorf("the om body holds %d children, want nothing drawn", kids)
			}
		})
	}
}

// eraLabelExtent reads one era label back as the span its text covers at the
// chart's 6.6-units-a-character estimate, so a test measures a label the way
// the page places it.
func eraLabelExtent(t *testing.T, x, anchor, text string) (lo, hi float64) {
	t.Helper()

	w := float64(len([]rune(text))) * 6.6
	at := mustFloat(t, x)
	if anchor == "end" {
		return at - w, at
	}
	return at, at + w
}

// The om trend draws one dashed marker per era mark and none for the panel's
// install events: a panel with two era cuts and fifteen install events draws
// two markers, each on its cut's day, with labels that never overprint.
// Reading m.events instead of m.era_marks draws fifteen and turns the marker
// count red.
func TestOMWeeklyMarkers(t *testing.T) {
	t.Parallel()

	weeks := []map[string]any{
		mangoPageWeek("2026-10-05", 27, 0.25),
		mangoPageWeek("2026-10-12", 34, 0.125),
		mangoPageWeek("2026-10-19", 21, 0.30),
		mangoPageWeek("2026-10-26", 18, 0.15),
	}
	eraMarks := []map[string]any{
		mangoPageEvent("2026-10-10", "the sandbox era began and every seat moved to a container"),
		mangoPageEvent("2026-10-11", "the pods replaced the sandboxes and the image was rebuilt"),
	}
	installs := make([]map[string]any, 0, 15)
	for i := 0; i < 15; i++ {
		installs = append(installs, mangoPageEvent(fmt.Sprintf("2026-10-%02d", 6+i), fmt.Sprintf("install event %d", i+1)))
	}

	dom := newPageDOM(t)
	m := mangoPageState(MangoFresh, "fresh")
	m["weekly"] = weeks
	m["era_marks"] = eraMarks
	m["events"] = installs
	if !omWeeklyDraw(t, dom, m) {
		t.Fatal("omWeeklyTrend drew no block for a fresh panel with four weeks")
	}

	xs := mangoAttrs(t, dom, "mgtmark", "x1")
	if len(xs) != 2 {
		t.Fatalf("the trend draws %d era markers for two era marks and fifteen events, want two", len(xs))
	}
	if dashes := mangoAttrs(t, dom, "mgtmark", "stroke-dasharray"); len(dashes) != 2 || dashes[0] != "3 3" || dashes[1] != "3 3" {
		t.Errorf("the era markers are dashed %q, want the dashed style on both", dashes)
	}
	// The x span runs from the first week to a week past the last, so each
	// marker stands on its era cut's day.
	first := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	for i, date := range []string{"2026-10-10", "2026-10-11"} {
		d, err := time.Parse("2006-01-02", date)
		if err != nil {
			t.Fatalf("reading the era date %q: %v", date, err)
		}
		wantX := 44 + float64(d.Sub(first))/float64(28*24*time.Hour)*(656-44)
		if got := mustFloat(t, xs[i]); math.Abs(got-wantX) > 0.05 {
			t.Errorf("the marker for %s is at x=%.1f, want x=%.1f on its day", date, got, wantX)
		}
	}

	texts := mangoTexts(t, dom, "mgtwhat")
	lxs := mangoAttrs(t, dom, "mgtwhat", "x")
	lys := mangoAttrs(t, dom, "mgtwhat", "y")
	anchors := mangoAttrs(t, dom, "mgtwhat", "text-anchor")
	if len(texts) != 2 || len(lxs) != 2 || len(lys) != 2 || len(anchors) != 2 {
		t.Fatalf("the trend draws %d era labels, want one per era mark (2)", len(texts))
	}
	for _, want := range []string{eraMarks[0]["what"].(string), eraMarks[1]["what"].(string)} {
		if !strings.Contains(strings.Join(texts, "|"), want) {
			t.Errorf("the era labels %q have no %q", texts, want)
		}
	}
	// Two labels that would cover each other on one row must take separate
	// rows; drawn over one another, their text runs together on screen.
	for i := 0; i < len(texts); i++ {
		for j := i + 1; j < len(texts); j++ {
			if lys[i] != lys[j] {
				continue
			}
			li, hi := eraLabelExtent(t, lxs[i], anchors[i], texts[i])
			lj, hj := eraLabelExtent(t, lxs[j], anchors[j], texts[j])
			if li < hj && lj < hi {
				t.Errorf("the era labels %q and %q share the row at y=%s and cover the same text, want distinct rows or non-touching labels", texts[i], texts[j], lys[i])
			}
		}
	}

	t.Run("no era marks draws no markers", func(t *testing.T) {
		t.Parallel()

		dom := newPageDOM(t)
		empty := mangoPageState(MangoFresh, "fresh")
		empty["weekly"] = weeks
		empty["era_marks"] = []map[string]any{}
		empty["events"] = installs
		if !omWeeklyDraw(t, dom, empty) {
			t.Fatal("omWeeklyTrend drew no block for a fresh panel with four weeks")
		}
		if got := mangoAttrs(t, dom, "mgtmark", "x1"); len(got) != 0 {
			t.Errorf("the trend draws %d markers with no era marks and fifteen events, want none", len(got))
		}
		if got := mangoAttrs(t, dom, "mgtwhat", "x"); len(got) != 0 {
			t.Errorf("the trend labels %d era marks with none present, want none", len(got))
		}
	})
}

// omLastChild reads the om body's last child, the block the render closed with.
func omLastChild(t *testing.T, dom *pageDOM) drawn {
	t.Helper()

	box := dom.element(t, "om")
	if box.Kids == 0 {
		t.Fatal("the om body holds no element")
	}
	return dom.descend(t, "om", box.Kids-1)
}

// omMangoWeeks is the Mango analysis the om body draws its weekly trend from:
// one fresh reading carrying the given weeks.
func omMangoWeeks(weeks ...map[string]any) map[string]any {
	m := mangoPageState(MangoFresh, "fresh")
	m["weekly"] = weeks
	return m
}

// The om review body ends with the weekly rejected-share trend, and it draws
// that trend even when the om records could not be read, because the trend
// reads the Mango analysis rather than the om records. A push that moves only
// s.mango must redraw the pane: leaving s.mango out of the pane's read list
// makes the second push skip the pane and leaves the first reading on screen.
func TestOMWeeklyInPanel(t *testing.T) {
	t.Parallel()

	t.Run("the body ends with the weekly block", func(t *testing.T) {
		t.Parallel()

		s := omPanelState(nil, nil, "")
		s["mango"] = omMangoWeeks(
			mangoPageWeek("2026-10-05", 27, 0.25),
			mangoPageWeek("2026-10-12", 34, 0.125),
		)
		dom := newPageDOM(t)
		dom.call(t, "renderOM", s)

		last := omLastChild(t, dom)
		if !hasClass(last, "mgt") {
			t.Fatalf("the om body ends with %q wearing %q, want the weekly block last", last.Text, last.Class)
		}
		if !strings.Contains(last.Text, "Rejected before landing, by week") {
			t.Errorf("the body's last block reads %q, want the weekly trend's heading", last.Text)
		}
		if !strings.Contains(last.Text, "10-12") || !strings.Contains(last.Text, "(34)") {
			t.Errorf("the body's last block reads %q, want the weeks the Mango analysis carries", last.Text)
		}
	})

	t.Run("the block still draws when the om read failed", func(t *testing.T) {
		t.Parallel()

		s := map[string]any{
			"reads": map[string]any{"om": map[string]any{
				"at": "2026-11-29T16:00:00Z", "every_sec": 60, "error": true, "stale": true,
			}},
			"mango": omMangoWeeks(
				mangoPageWeek("2026-10-05", 27, 0.25),
				mangoPageWeek("2026-10-12", 34, 0.125),
			),
		}
		dom := newPageDOM(t)
		dom.call(t, "renderOM", s)

		if got := dom.descend(t, "om", 0).Text; got != "unavailable — the om records could not be read" {
			t.Fatalf("the body opens with %q, want the failed read's line", got)
		}
		last := omLastChild(t, dom)
		if !hasClass(last, "mgt") {
			t.Fatalf("the om body ends with %q wearing %q after a failed read, want the weekly block last", last.Text, last.Class)
		}
		if !strings.Contains(last.Text, "Rejected before landing, by week") {
			t.Errorf("the body's last block reads %q after a failed read, want the weekly trend's heading", last.Text)
		}
	})

	t.Run("a push that changes only s.mango redraws the pane", func(t *testing.T) {
		t.Parallel()

		first := omPanelState(nil, nil, "")
		first["mango"] = omMangoWeeks(
			mangoPageWeek("2026-09-07", 10, 0.10),
			mangoPageWeek("2026-09-14", 12, 0.20),
		)
		second := omPanelState(nil, nil, "")
		second["mango"] = omMangoWeeks(
			mangoPageWeek("2026-10-05", 27, 0.25),
			mangoPageWeek("2026-10-12", 34, 0.125),
		)

		dom := newPageDOM(t)
		// The om section starts closed, and a push leaves a closed section's
		// body alone; open it so both pushes draw into #om itself.
		dom.press(t, "om", "click")
		push := func(s map[string]any) {
			t.Helper()

			expr := "(function () { var s = " + mustJSONString(t, s) +
				"; pushBegin(s, false); try { renderOM(s); pushCommit(); } finally { pushEnd(); } return true; })()"
			if _, err := dom.vm.RunString(expr); err != nil {
				t.Fatalf("pushing a reading: %v", err)
			}
		}

		push(first)
		if got := omLastChild(t, dom).Text; !strings.Contains(got, "09-07") || !strings.Contains(got, "(10)") {
			t.Fatalf("the first push draws %q, want the first reading's weeks", got)
		}

		push(second)
		got := omLastChild(t, dom).Text
		if !strings.Contains(got, "10-12") || !strings.Contains(got, "(34)") || strings.Contains(got, "09-07") {
			t.Errorf("after a push that changes only s.mango the body reads %q, want the second reading's weeks: the pane skipped a reading it draws from", got)
		}
	})
}
