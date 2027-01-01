package dashboard

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// dayColumn is one day's column: its classes and hover, the count it reads, the
// height of its bar (empty when it draws none) and its date.
type dayColumn struct{ Class, Title, Count, Height, Day string }

// dayBars is the chart as a reader sees it: the title line, then the columns.
type dayBars struct {
	Class, Title, TitleClass string
	Columns                  []dayColumn
}

// landingDayBarsOf runs landingDayBars over the JavaScript value expr and reads
// back the chart, or nil when it returned null.
func landingDayBarsOf(t *testing.T, p *pageDOM, expr string) *dayBars {
	t.Helper()

	v, err := p.vm.RunString(`JSON.stringify((function (b) {
  if (!b) return null;
  return {class: b.className, title: b.children.__arr[0].textContent, titleClass: b.children.__arr[0].className,
    columns: b.children.__arr[1].children.__arr.map(function (c) {
      var bar = __find(c, ".hok");
      return {class: c.className, title: c.title, count: __find(c, ".dcount").textContent,
        height: bar ? bar.style.height : "", day: __find(c, ".dday").textContent};
    })};
})(landingDayBars(` + expr + `)))`)
	if err != nil {
		t.Fatalf("landingDayBars(%s): %v", expr, err)
	}
	if v.String() == "null" {
		return nil
	}
	var out dayBars
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading landingDayBars(%s): %v", expr, err)
	}
	return &out
}

// wantColumns fails unless the chart holds exactly the want columns, in order.
func wantColumns(t *testing.T, bars *dayBars, want ...dayColumn) {
	t.Helper()

	if bars == nil || len(bars.Columns) != len(want) {
		t.Fatalf("chart = %+v, want %d columns", bars, len(want))
	}
	for i := range want {
		if bars.Columns[i] != want[i] {
			t.Errorf("column %d = %+v, want %+v", i, bars.Columns[i], want[i])
		}
	}
}

// The landings-per-day chart draws one column per day in feed order: its count,
// a bar as tall as its share of the largest day, and its date as MM-DD. A day
// with no landings draws its count and date and no bar. The last column is
// today, and every hover names the full date and the count.
func TestLandingsDayBars(t *testing.T) {
	t.Parallel()

	t.Run("one column per day in feed order, with its count, bar share and date", func(t *testing.T) {
		t.Parallel()

		p := newPageDOM(t)
		bars := landingDayBarsOf(t, p, `[
			{"day":"2026-11-28","landed":42}, {"day":"2026-11-29","landed":84},
			{"day":"2026-11-30","landed":21}, {"day":"2026-12-01","landed":63}]`)
		if bars == nil || bars.Class != "ldays" || bars.TitleClass != "k title" || bars.Title != "landings per day, last 14 days" {
			t.Fatalf("chart = %+v, want the ldays block under the title landings per day, last 14 days", bars)
		}
		wantColumns(t, bars,
			dayColumn{Class: "dbar", Title: "2026-11-28 · 42 landed", Count: "42", Height: "50%", Day: "11-28"},
			dayColumn{Class: "dbar", Title: "2026-11-29 · 84 landed", Count: "84", Height: "100%", Day: "11-29"},
			dayColumn{Class: "dbar", Title: "2026-11-30 · 21 landed", Count: "21", Height: "25%", Day: "11-30"},
			dayColumn{Class: "dbar dtoday", Title: "2026-12-01 · 63 landed · today so far", Count: "63", Height: "75%", Day: "12-01"},
		)
	})

	t.Run("a day with no landings, or no landed field, draws its count and date and no bar", func(t *testing.T) {
		t.Parallel()

		p := newPageDOM(t)
		bars := landingDayBarsOf(t, p, `[
			{"day":"2026-11-29","landed":0}, {"day":"2026-11-30"}, {"day":"2026-12-01","landed":4}]`)
		wantColumns(t, bars,
			dayColumn{Class: "dbar", Title: "2026-11-29 · 0 landed", Count: "0", Height: "", Day: "11-29"},
			dayColumn{Class: "dbar", Title: "2026-11-30 · 0 landed", Count: "0", Height: "", Day: "11-30"},
			dayColumn{Class: "dbar dtoday", Title: "2026-12-01 · 4 landed · today so far", Count: "4", Height: "100%", Day: "12-01"},
		)
	})

	t.Run("a bar for a day with landings is at least 1 percent tall", func(t *testing.T) {
		t.Parallel()

		p := newPageDOM(t)
		bars := landingDayBarsOf(t, p, `[{"day":"2026-11-29","landed":1}, {"day":"2026-11-30","landed":1000}]`)
		if bars == nil || len(bars.Columns) != 2 || bars.Columns[0].Height != "1%" {
			t.Errorf("a 1-landing day beside 1000 reads %+v, want a 1%% bar", bars)
		}
	})

	t.Run("an empty list, a missing value or only non-object entries draw null", func(t *testing.T) {
		t.Parallel()

		for _, expr := range []string{"[]", "null", "undefined", `["x", 3, null, true]`} {
			if bars := landingDayBarsOf(t, newPageDOM(t), expr); bars != nil {
				t.Errorf("landingDayBars(%s) = %+v, want null", expr, bars)
			}
		}
	})

	t.Run("a non-object entry among real days is skipped without throwing", func(t *testing.T) {
		t.Parallel()

		p := newPageDOM(t)
		bars := landingDayBarsOf(t, p, `[
			{"day":"2026-11-29","landed":2}, "junk", null, 7, {"day":"2026-11-30","landed":4}]`)
		wantColumns(t, bars,
			dayColumn{Class: "dbar", Title: "2026-11-29 · 2 landed", Count: "2", Height: "50%", Day: "11-29"},
			dayColumn{Class: "dbar dtoday", Title: "2026-11-30 · 4 landed · today so far", Count: "4", Height: "100%", Day: "11-30"},
		)
	})
}

// dayBarRule returns the declarations of the one top-level rule whose selector
// is sel, keyed by property. The day chart's rules are scoped under .ldays
// because the velocity rows share the .dbars and .dbar class names and place
// their bars absolutely; an unscoped rule would reflow those rows.
func dayBarRule(t *testing.T, sel string) map[string]string {
	t.Helper()

	decls := map[string]string{}
	for _, decl := range strings.Split(topRule(t, sel), ";") {
		if prop, val, ok := strings.Cut(decl, ":"); ok {
			decls[strings.TrimSpace(prop)] = strings.TrimSpace(val)
		}
	}
	return decls
}

// The landings-per-day chart is styled as a bar chart: a fixed-height flex row
// of equal-width columns aligned to the bottom, each bar with a 1px floor, the
// today column's bar muted, and the count and date in the pane's muted text.
// Each row fails when its rule is removed or changed.
func TestLandingsDayBarsStyle(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, sel string
		want      map[string]string
	}{
		{
			name: "the columns sit in a fixed-height flex row",
			sel:  ".ldays .dbars",
			want: map[string]string{"display": "flex", "align-items": "stretch", "gap": "2px", "height": "150px"},
		},
		{
			name: "each day is an equal-width column aligned to the bottom",
			sel:  ".ldays .dbar",
			want: map[string]string{"position": "static", "background": "none", "flex": "1", "display": "flex", "flex-direction": "column", "justify-content": "flex-end", "align-items": "stretch", "min-width": "0", "text-align": "center"},
		},
		{
			name: "a day's bar is at least 1px tall",
			sel:  ".ldays .dbar i",
			want: map[string]string{"display": "block", "min-height": "1px"},
		},
		{
			name: "today's bar is muted",
			sel:  ".ldays .dtoday i",
			want: map[string]string{"opacity": ".5"},
		},
		{
			name: "the count and the date use the pane's muted text at a small size",
			sel:  ".ldays .dcount,.ldays .dday",
			want: map[string]string{"font-size": "11px", "color": "var(--dim)", "white-space": "nowrap", "overflow": "hidden"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			decls := dayBarRule(t, tc.sel)
			for prop, want := range tc.want {
				if got := decls[prop]; got != want {
					t.Errorf("the %s rule sets %s to %q, want %q", tc.sel, prop, got, want)
				}
			}
		})
	}
}

// splitBlock is the estimate split as a reader sees it: its class, the classes of
// its two children, the classes of the blocks inside the left child in order, and
// whether the second child is the chart the call was given.
type splitBlock struct {
	Class      string   `json:"class"`
	Kids       []string `json:"kids"`
	Left       []string `json:"left"`
	ChartIsArg bool     `json:"chartIsArg"`
}

// The three blocks the split takes come from the page's own functions, so each
// fixture is the input that function reads: one judged day, one band with
// landings, and a chart over two days.
const (
	splitDayRows = `estimateDayRows([{"day":"2026-11-30","n":6,"median_ratio":1.25,"within_25":0.5}])`
	splitBands   = `estimateBandRows({"state":"ok","estimate_bands":[{"band":"1-3","landings":5,"rejected_share":0.2,"overrun_share":0.1}]})`
	splitChart   = `landingDayBars([{"day":"2026-11-30","landed":4},{"day":"2026-12-01","landed":2}])`
)

// estimateSplitOf runs estimateSplit over the JavaScript expressions day, bands and
// chart and reads back the split, or nil when it returned null. The chart is
// compared by identity, so a split that copied it would read as not the chart.
func estimateSplitOf(t *testing.T, p *pageDOM, day, bands, chart string) *splitBlock {
	t.Helper()

	v, err := p.vm.RunString(`JSON.stringify((function (day, bands, chart) {
  var s = estimateSplit(day, bands, chart);
  if (!s) return null;
  var left = s.children.__arr[0];
  return {class: s.className,
    kids: s.children.__arr.map(function (c) { return c.className; }),
    left: left.children.__arr.map(function (c) { return c.className; }),
    chartIsArg: s.children.__arr[1] === chart};
})(` + day + `, ` + bands + `, ` + chart + `))`)
	if err != nil {
		t.Fatalf("estimateSplit(%s, %s, %s): %v", day, bands, chart, err)
	}
	if v.String() == "null" {
		return nil
	}
	var out splitBlock
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading estimateSplit(%s, %s, %s): %v", day, bands, chart, err)
	}
	return &out
}

// With a chart, the split is an estsplit: its first child, estleft, holds the day
// block and then the band block, and its second child is the chart. A block that
// is null is left out of estleft and the chart is still the second child. Each row
// pins one placement: a dropped block, the two blocks in the other order, or the
// chart moved into estleft.
func TestLandingsEstimateSplit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, day, bands string
		wantLeft         []string
	}{
		{name: "both blocks sit in estleft, the day block first", day: splitDayRows, bands: splitBands, wantLeft: []string{"estdays", "estbands"}},
		{name: "a null day block leaves only the band block in estleft", day: "null", bands: splitBands, wantLeft: []string{"estbands"}},
		{name: "a null band block leaves only the day block in estleft", day: splitDayRows, bands: "null", wantLeft: []string{"estdays"}},
		{name: "two null blocks leave estleft empty", day: "null", bands: "null", wantLeft: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			split := estimateSplitOf(t, newPageDOM(t), tc.day, tc.bands, splitChart)
			if split == nil || split.Class != "estsplit" || !slices.Equal(split.Kids, []string{"estleft", "ldays"}) {
				t.Fatalf("split = %+v, want an estsplit of estleft then the ldays chart", split)
			}
			if !slices.Equal(split.Left, tc.wantLeft) {
				t.Errorf("estleft holds %v, want %v", split.Left, tc.wantLeft)
			}
			if !split.ChartIsArg {
				t.Errorf("the second child is not the chart the call was given")
			}
		})
	}
}

// With a null or missing chart, estimateSplit returns null whatever the two blocks
// are, and it never throws: a missing argument reads the same as a null one. The
// rows cover a null and a missing chart with each combination of blocks.
func TestLandingsEstimateSplitWithoutChart(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, day, bands, chart string
	}{
		{name: "a null chart with both blocks", day: splitDayRows, bands: splitBands, chart: "null"},
		{name: "a null chart with a null day block", day: "null", bands: splitBands, chart: "null"},
		{name: "a null chart with a null band block", day: splitDayRows, bands: "null", chart: "null"},
		{name: "a missing chart with both blocks", day: splitDayRows, bands: splitBands, chart: "undefined"},
		{name: "a missing chart with two null blocks", day: "null", bands: "null", chart: "undefined"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if split := estimateSplitOf(t, newPageDOM(t), tc.day, tc.bands, tc.chart); split != nil {
				t.Errorf("split = %+v, want null", split)
			}
		})
	}
}

// landingDaysPane is the velocity reading with one estimate day, the Mango bands
// and a follow-up line. A nil landing leaves landing_days out, as a feed written
// before the field existed does.
func landingDaysPane(landing []any) map[string]any {
	st := velocityPaneReading()
	trend := st["trend"].(map[string]any)
	trend["estimate_days"] = []any{
		map[string]any{"day": "2026-11-26", "n": 5, "median_ratio": 1.1, "within_25": 0.6},
	}
	if landing != nil {
		trend["landing_days"] = landing
	}
	st["mango"] = landingsBandsFive()
	st["followups"] = map[string]any{"open": 2, "filed_week": 1, "share_pct": 10}
	return st
}

// landingDaysShape is the drawn Landings body: the estsplit count, the classes
// of the body's children and of the split's, its estleft and everything inside
// it, and the text of the split and of the pane.
type landingDaysShape struct {
	Splits int      `json:"splits"`
	Body   []string `json:"body"`
	Split  []string `json:"split"`
	Left   []string `json:"left"`
	Inside []string `json:"inside"`
	Text   string   `json:"text"`
	Pane   string   `json:"pane"`
}

// landingDaysBody reads the Landings body the page drew.
func landingDaysBody(t *testing.T, p *pageDOM) landingDaysShape {
	t.Helper()

	raw := pageExpr(t, p, `JSON.stringify((function () {
  var trend = document.getElementById("trend"), splits = [], inside = [];
  function classes(list) { return list.map(function (c) { return c.className || ""; }); }
  __walk(trend, function (c) { if (__cls(c, "estsplit")) splits.push(c); });
  var out = {splits: splits.length, body: classes(__find(trend, ".lheadbody")._kids), split: [], left: [], inside: [], text: "", pane: trend.textContent};
  if (splits.length) {
    out.split = classes(splits[0]._kids);
    out.left = classes(splits[0]._kids[0]._kids);
    __walk(splits[0], function (c) { inside.push(c.className || ""); });
    out.inside = inside;
    out.text = splits[0].textContent;
  }
  return out;
})())`)
	var out landingDaysShape
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("reading the Landings body %q: %v", raw, err)
	}
	return out
}

// The estimate blocks and the day chart are one split after the difference rows,
// with nothing else of the pane inside it.
func TestLandingsDaySplit(t *testing.T) {
	t.Parallel()

	t.Run("with landing days the estimate blocks and the chart are one split after the difference rows", func(t *testing.T) {
		t.Parallel()

		p := newPageDOM(t)
		p.call(t, "renderTrend", landingDaysPane([]any{
			map[string]any{"day": "2026-11-30", "landed": 4},
			map[string]any{"day": "2026-12-01", "landed": 2},
		}))
		got := landingDaysBody(t, p)
		if got.Splits != 1 {
			t.Fatalf("the body draws %d estsplit blocks, want one", got.Splits)
		}
		wantBody := []string{"k title", "hbars", "vpoints", "axis", "vdiff", "estsplit", "empty", "empty", "k title"}
		if !slices.Equal(got.Body, wantBody) {
			t.Errorf("the body's children are %v, want %v: the split follows the difference rows and the notes follow the split", got.Body, wantBody)
		}
		if !slices.Equal(got.Split, []string{"estleft", "ldays"}) {
			t.Errorf("the split holds %v, want the estimate text then the day chart", got.Split)
		}
		if !slices.Equal(got.Left, []string{"estdays", "estbands"}) {
			t.Errorf("estleft holds %v, want the day block then the band block", got.Left)
		}
		for _, outside := range []string{"kv", "hbars", "axis", "vpoints", "vdiff", "lheadbody"} {
			if slices.Contains(got.Inside, outside) {
				t.Errorf("the split holds a %q element, want the figures, bars, axis and difference rows outside it", outside)
			}
		}
		// The stage, load and follow-up lines sit in the collapsible body below the
		// bars: each is in the pane and not the split. The fixture has no stages or
		// load, so the first two draw their empty notes.
		for _, line := range []string{"no stage lines in the last 24 hours", "no load history yet", "follow-ups: "} {
			if !strings.Contains(got.Pane, line) {
				t.Errorf("the pane does not draw %q", line)
			}
			if strings.Contains(got.Text, line) {
				t.Errorf("the split holds %q, want that line outside it", line)
			}
		}
	})

	for _, tc := range []struct {
		name    string
		landing []any
	}{
		{name: "a missing landing_days field", landing: nil},
		{name: "an empty landing_days list", landing: []any{}},
	} {
		t.Run(tc.name+" draws the estimate blocks in the body as before, with no split", func(t *testing.T) {
			t.Parallel()

			p := newPageDOM(t)
			p.call(t, "renderTrend", landingDaysPane(tc.landing))
			got := landingDaysBody(t, p)
			if got.Splits != 0 {
				t.Fatalf("the body draws %d estsplit blocks, want none", got.Splits)
			}
			wantBody := []string{"k title", "hbars", "vpoints", "axis", "vdiff", "estdays", "estbands", "empty", "empty", "k title"}
			if !slices.Equal(got.Body, wantBody) {
				t.Errorf("the body's children are %v, want %v: the day block then the band block, then the notes", got.Body, wantBody)
			}
		})
	}
}

// The estimate split is a two-column grid: the estimate text on the left and the
// landings-per-day chart on the right, two equal tracks, a 24 px gap and each
// block at the top. Below 900 px the split stacks to one track. Each row fails
// when its declaration is removed or changed.
func TestLandingsDaySplitStyle(t *testing.T) {
	t.Parallel()

	t.Run("the split is a grid of two equal columns with a 24px gap, aligned to the top", func(t *testing.T) {
		t.Parallel()

		decls := dayBarRule(t, ".estsplit")
		for prop, want := range map[string]string{
			"display":               "grid",
			"grid-template-columns": "minmax(0,1fr) minmax(0,1fr)",
			"gap":                   "24px",
			"align-items":           "start",
		} {
			if got := decls[prop]; got != want {
				t.Errorf("the .estsplit rule sets %s to %q, want %q", prop, got, want)
			}
		}
	})

	t.Run("below 900px the split stacks to one column", func(t *testing.T) {
		t.Parallel()

		for _, rule := range landingsConditionalRules(t) {
			if rule.Sel == ".estsplit" && strings.Contains(rule.At, "max-width:900px") && rule.Decls["grid-template-columns"] == "1fr" {
				return
			}
		}
		t.Error("no max-width:900px rule stacks the .estsplit to one column, so a narrow column draws the text and the chart side by side")
	})
}

// rollingChart is the landings-per-day chart with its rolling series as a reader sees it.
type rollingChart struct {
	Kids       []string `json:"kids"`
	Label      string   `json:"label"`
	LabelClass string   `json:"labelClass"`
	Heights    []string `json:"heights"`
	Plots      int      `json:"plots"`
	Line       *struct {
		Class, ViewBox, Preserve, Points, Stroke, Vector, Fill string
		Polyline, RigColor                                     bool
	} `json:"line"`
}

// rollingChartOf runs landingDayBars over the JavaScript argument list args.
func rollingChartOf(t *testing.T, p *pageDOM, args string) *rollingChart {
	t.Helper()
	v, err := p.vm.RunString(`JSON.stringify((function (b) {
  function cls(e) { return e.className || e.attr_class || ""; }
  function has(c, x) { return (" " + c + " ").indexOf(" " + x + " ") >= 0; }
  var kids = b.children.__arr, out = {kids: kids.map(cls), heights: [], plots: 0, line: null};
  var bars = kids.filter(function (k) { return has(cls(k), "dbars"); })[0];
  var label = kids.filter(function (k) { return has(cls(k), "droll"); })[0];
  out.label = label ? label.textContent : ""; out.labelClass = label ? cls(label) : "";
  bars.children.__arr.forEach(function (c) {
    if (has(cls(c), "dbar")) { var bar = __find(c, ".hok"); out.heights.push(bar ? bar.style.height : ""); if (__find(c, ".dplot")) out.plots++; }
    if (has(cls(c), "dline")) { var pl = c._kids.filter(function (k) { return k.tagName === "POLYLINE"; })[0];
      out.line = {class: cls(c), viewBox: c.attr_viewBox || "", preserve: c.attr_preserveAspectRatio || "", polyline: !!pl, points: pl ? pl.attr_points || "" : "", stroke: pl ? pl.attr_stroke || "" : "", fill: pl ? pl.attr_fill || "" : "", vector: pl ? pl.attr_["vector-effect"] || "" : "", rigColor: pl && (LANDING_RIG_COLORS.some(function (r) { return r[1] === pl.attr_stroke; }) || pl.attr_stroke === LANDING_RIG_OTHER)}; }
  });
  return out;
})(landingDayBars(` + args + `)))`)
	if err != nil {
		t.Fatalf("landingDayBars(%s): %v", args, err)
	}
	var out rollingChart
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading landingDayBars(%s): %v", args, err)
	}
	return &out
}

func TestLandingDayBarsRollingLine(t *testing.T) {
	t.Parallel()
	const days = `[{"day":"2026-11-29","landed":4},{"day":"2026-11-30","landed":8}]`
	t.Run("no series leaves the bars as before, with each column holding a plot element", func(t *testing.T) {
		t.Parallel()
		got := rollingChartOf(t, newPageDOM(t), days)
		if got.Line != nil || got.Label != "" || !slices.Equal(got.Kids, []string{"k title", "dbars"}) || !slices.Equal(got.Heights, []string{"50%", "100%"}) || got.Plots != 2 {
			t.Errorf("chart = %+v, want bars 50%%, 100%% in two plot elements and no label or line", got)
		}
	})
	t.Run("an empty series draws no line and no label", func(t *testing.T) {
		t.Parallel()
		got := rollingChartOf(t, newPageDOM(t), days+`, []`)
		if got.Line != nil || got.Label != "" || !slices.Equal(got.Kids, []string{"k title", "dbars"}) {
			t.Errorf("chart = %+v, want no line and no label", got)
		}
	})
	t.Run("a peak above every day sets the shared scale, so the bars shrink under it", func(t *testing.T) {
		t.Parallel()
		got := rollingChartOf(t, newPageDOM(t), days+`, [{"day":"2026-11-29","frac":0.5,"at":"2026-11-29T12:00:00+01:00","n":8},{"day":"2026-11-30","frac":0.25,"at":"2026-11-30T06:00:00+01:00","n":16}]`)
		if !slices.Equal(got.Heights, []string{"25%", "50%"}) || got.Line == nil || got.Line.Class != "dline" || got.Line.ViewBox != "0 0 2 16" || got.Line.Preserve != "none" || !got.Line.Polyline || got.Line.Points != "0.5,8 1.25,0" || got.Line.Vector != "non-scaling-stroke" || got.Line.Fill != "none" || got.Label != "rolling 24h · peak 16 · 11-30 06:00" {
			t.Errorf("chart = %+v, line = %+v, want bars 25%%, 50%%, dline viewBox 0 0 2 16 points 0.5,8 1.25,0 and peak 16 at 11-30 06:00", got, got.Line)
		}
	})
	t.Run("a point whose day has no column or whose n is not finite is skipped", func(t *testing.T) {
		t.Parallel()
		got := rollingChartOf(t, newPageDOM(t), days+`, [null, 7, {"day":"2026-11-29","frac":0.5,"at":"2026-11-29T05:00:00+01:00","n":2},{"day":"2026-12-05","frac":0.5,"at":"2026-12-05T09:00:00+01:00","n":99},{"day":"2026-11-29","frac":0.1,"at":"2026-11-29T04:00:00+01:00","n":"x"},{"day":"2026-11-30","frac":"x","at":"2026-11-30T10:00:00+01:00","n":6},{"day":"2026-11-30","frac":0.5,"at":"2026-11-30T12:00:00+01:00","n":4},{"day":"2026-11-30","frac":0.9,"at":"2026-11-30T20:00:00+01:00","n":null}]`)
		if !slices.Equal(got.Heights, []string{"50%", "100%"}) || got.Line == nil || got.Line.ViewBox != "0 0 2 8" || got.Line.Points != "0.5,6 1.5,4" || got.Label != "rolling 24h · peak 4 · 11-30 12:00" {
			t.Errorf("chart = %+v, line = %+v, want bars 50%%, 100%%, viewBox 0 0 2 8, points 0.5,6 1.5,4 and peak 4", got, got.Line)
		}
	})
	t.Run("a negative n is drawn as 0, as day counts are", func(t *testing.T) {
		t.Parallel()
		got := rollingChartOf(t, newPageDOM(t), days+`, [{"day":"2026-11-29","frac":0.5,"at":"2026-11-29T08:00:00+01:00","n":-3},{"day":"2026-11-30","frac":0.5,"at":"2026-11-30T12:00:00+01:00","n":2}]`)
		if !slices.Equal(got.Heights, []string{"50%", "100%"}) || got.Line == nil || got.Line.ViewBox != "0 0 2 8" || got.Line.Points != "0.5,8 1.5,6" || got.Label != "rolling 24h · peak 2 · 11-30 12:00" {
			t.Errorf("chart = %+v, line = %+v, want bars 50%%, 100%%, viewBox 0 0 2 8, points 0.5,8 1.5,6 and peak 2", got, got.Line)
		}
	})
	t.Run("the label reads the first point with the largest n, its date and its local hour", func(t *testing.T) {
		t.Parallel()
		got := rollingChartOf(t, newPageDOM(t), `[{"day":"2026-11-28","landed":1},{"day":"2026-11-29","landed":2},{"day":"2026-11-30","landed":3}], [{"day":"2026-11-28","frac":0.25,"at":"2026-11-28T07:00:00+01:00","n":5},{"day":"2026-11-29","frac":0.5,"at":"2026-11-29T13:00:00+01:00","n":9},{"day":"2026-11-30","frac":0.75,"at":"2026-11-30T22:00:00+01:00","n":9}]`)
		if got.Label != "rolling 24h · peak 9 · 11-29 13:00" || got.LabelClass != "droll" || !slices.Equal(got.Kids, []string{"k title", "droll", "dbars"}) {
			t.Errorf("chart = %+v, want a droll under the title reading the first peak at 11-29 13:00", got)
		}
	})
	t.Run("the line is styled under .ldays over the plot band in a color no rig uses, without taking hover", func(t *testing.T) {
		t.Parallel()
		p := newPageDOM(t)
		got := rollingChartOf(t, p, days+`, [{"day":"2026-11-29","frac":0.5,"at":"2026-11-29T12:00:00+01:00","n":4},{"day":"2026-11-30","frac":0.5,"at":"2026-11-30T12:00:00+01:00","n":8}]`)
		if got.Line == nil || got.Line.Stroke == "" || got.Line.RigColor {
			t.Errorf("line = %+v, want a stroke color no rig color uses", got.Line)
		}
		line, barRow, counts := dayBarRule(t, ".ldays .dline"), dayBarRule(t, ".ldays .dbars"), dayBarRule(t, ".ldays .dcount,.ldays .dday")
		top, height, fixed := cssPxValue(t, line["top"]), cssPxValue(t, line["height"]), cssPxValue(t, counts["height"])
		if line["pointer-events"] != "none" || line["position"] != "absolute" || top != fixed || height != cssPxValue(t, barRow["height"])-2*fixed || dayBarRule(t, ".ldays .dplot")["flex"] != "1" {
			t.Errorf(".ldays .dline = %v, .ldays .dplot must fill flex:1, want the absolute line over the plot band with no pointer events", line)
		}
	})
}
