package dashboard

import (
	"encoding/json"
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
// today, and every hover names the full date and the count (gt-y0ed1a).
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
// Each row fails when its rule is removed or changed (gt-6kxpvc).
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
			want: map[string]string{"position": "static", "flex": "1", "display": "flex", "flex-direction": "column", "justify-content": "flex-end", "align-items": "stretch", "min-width": "0", "text-align": "center"},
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
