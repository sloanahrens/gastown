package dashboard

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

// rigSegment is one rig's segment as landingRigSeries returns it.
type rigSegment struct {
	Rig, Color string
	Total      int
}

// landingRigSeriesOf runs landingRigSeries over expr and reads back the segments.
func landingRigSeriesOf(t *testing.T, p *pageDOM, expr string) []rigSegment {
	t.Helper()

	v, err := p.vm.RunString(`JSON.stringify(landingRigSeries(` + expr + `))`)
	if err != nil {
		t.Fatalf("landingRigSeries(%s): %v", expr, err)
	}
	var out []rigSegment
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading landingRigSeries(%s): %v", expr, err)
	}
	return out
}

// The chart's rigs come out in table order with their table colors and window
// totals, unlisted rigs follow by name in grey, and a rig with no landing or a
// day with no rigs list adds nothing (gt-hbvh95).
func TestLandingsRigSeries(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, days string
		want       []rigSegment
	}{
		{"listed rigs come out in table order, whatever order the days list them",
			`[{"landed":5,"rigs":[{"rig":"testpolicy","landed":2},{"rig":"gastown","landed":3}]},
			  {"landed":5,"rigs":[{"rig":"devops","landed":1},{"rig":"gastown","landed":4}]}]`,
			[]rigSegment{{"gastown", "#58a6ff", 7}, {"devops", "#3fb950", 1}, {"testpolicy", "#6e7bff", 2}}},
		{"unlisted rigs follow the listed ones by name, grey",
			`[{"landed":6,"rigs":[{"rig":"zeta","landed":1},{"rig":"om","landed":2},{"rig":"alpha","landed":3}]}]`,
			[]rigSegment{{"om", "#b392f0", 2}, {"alpha", "#7d8896", 3}, {"zeta", "#7d8896", 1}}},
		{"a rig with no landing, no name or no count above zero is left out",
			`[{"landed":4,"rigs":[{"rig":"beads","landed":0},{"rig":"hm"},{"rig":"","landed":3},{"landed":2},{"rig":"mango","landed":-1},{"rig":"toolbox","landed":4}]}]`,
			[]rigSegment{{"toolbox", "#c9d1d9", 4}}},
		{"a day with no rigs list or a non-object entry adds nothing",
			`[{"landed":5}, null, 7, {"landed":0,"rigs":null}]`, nil},
		{"no days adds nothing", `null`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := landingRigSeriesOf(t, newPageDOM(t), tc.days); !slices.Equal(got, tc.want) {
				t.Errorf("series = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A day's bar is a stack of per-rig segments with a legend under the chart. Like
// the day bars, the rules are scoped under .ldays: the stack fills its column and
// ends at the bottom, a segment keeps a 3px floor, and the legend is a muted row
// of swatches that wraps. Each row fails when its rule is removed or a
// declaration changes (gt-i95xlf).
func TestLandingsRigStyle(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, sel string
		want      map[string]string
	}{
		{name: "a day's bar is a stack that fills its column and ends at the bottom", sel: ".ldays .dstack",
			want: map[string]string{"display": "flex", "flex-direction": "column", "justify-content": "flex-end", "width": "100%"}},
		{name: "a segment is at least 3px tall", sel: ".ldays .dbar .dstack i",
			want: map[string]string{"min-height": "3px"}},
		{name: "the legend is a muted row of entries that wraps", sel: ".ldays .dlegend",
			want: map[string]string{"display": "flex", "flex-wrap": "wrap", "gap": "4px 12px", "font-size": "11px", "color": "var(--dim)"}},
		{name: "a legend entry is a row of a swatch and its text", sel: ".ldays .dlegend span",
			want: map[string]string{"display": "inline-flex", "align-items": "center", "gap": "4px"}},
		{name: "a swatch is an 8px square", sel: ".ldays .dlegend b",
			want: map[string]string{"display": "inline-block", "width": "8px", "height": "8px"}},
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

	t.Run("the segment rule leaves the height to each segment's own style", func(t *testing.T) {
		t.Parallel()

		if got, ok := dayBarRule(t, ".ldays .dbar .dstack i")["height"]; ok {
			t.Errorf("the .ldays .dbar .dstack i rule sets height to %q, want no height so each segment's own share applies", got)
		}
	})
}

// dayStack is one day's stack as a reader sees it: its height and its segments,
// bottom to top.
type dayStack struct {
	Class, Height string
	Segments      []stackSegment
}

type stackSegment struct{ Class, Height, Background, Title string }

// landingDayStackOf runs landingDayStack over the arguments expr and reads back the
// stack, or nil when it returned null.
func landingDayStackOf(t *testing.T, p *pageDOM, expr string) *dayStack {
	t.Helper()

	v, err := p.vm.RunString(`JSON.stringify((function (s) {
  return s && {class: s.className, height: s.style.height, segments: s.children.__arr.map(function (i) {
    return {class: i.className, height: i.style.height, background: i.style.background, title: i.title};
  })};
})(landingDayStack(` + expr + `)))`)
	if err != nil {
		t.Fatalf("landingDayStack(%s): %v", expr, err)
	}
	var out *dayStack
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading landingDayStack(%s): %v", expr, err)
	}
	return out
}

// A day's stack holds a segment per series rig that landed that day, in series
// order, each as tall as its share of the day's total and titled with its rig. A
// day with no total, no largest day or no counted rig draws nothing, and the
// shares of a day sum to 100 (gt-sq1rk7).
func TestLandingsRigDayStack(t *testing.T) {
	t.Parallel()

	t.Run("two rigs draw two segments in series order, with shares, colors and titles", func(t *testing.T) {
		t.Parallel()

		got := landingDayStackOf(t, newPageDOM(t), `
			[{"rig":"devops","landed":1},{"rig":"gastown","landed":3}],
			[{"rig":"gastown","color":"#58a6ff","total":5},{"rig":"devops","color":"#3fb950","total":3}], 4, 8`)
		want := &dayStack{Class: "dstack", Height: "50%", Segments: []stackSegment{
			{Height: "75%", Background: "#58a6ff", Title: "rig gastown"},
			{Height: "25%", Background: "#3fb950", Title: "rig devops"},
		}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("stack = %+v, want %+v", got, want)
		}
	})

	t.Run("a stack is at least 1% tall", func(t *testing.T) {
		t.Parallel()

		got := landingDayStackOf(t, newPageDOM(t), `
			[{"rig":"gastown","landed":1}], [{"rig":"gastown","color":"#58a6ff","total":5}], 1, 1000`)
		want := &dayStack{Class: "dstack", Height: "1%", Segments: []stackSegment{
			{Height: "100%", Background: "#58a6ff", Title: "rig gastown"},
		}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("stack = %+v, want %+v", got, want)
		}
	})

	t.Run("the shares sum to 100 when the rig counts sum to the total", func(t *testing.T) {
		t.Parallel()

		got := landingDayStackOf(t, newPageDOM(t), `
			[{"rig":"a","landed":1},{"rig":"b","landed":1},{"rig":"c","landed":2}],
			[{"rig":"a","color":"#111111","total":1},{"rig":"b","color":"#222222","total":1},{"rig":"c","color":"#333333","total":2}], 4, 4`)
		if got == nil {
			t.Fatal("landingDayStack returned null, want three segments")
		}
		want := []string{"25%", "25%", "50%"}
		var heights []string
		for _, s := range got.Segments {
			heights = append(heights, s.Height)
		}
		if !reflect.DeepEqual(heights, want) {
			t.Errorf("segment heights = %q, want %q", heights, want)
		}
	})

	const gastown = `[{"rig":"gastown","color":"#58a6ff","total":5}]`
	for _, tc := range []struct{ name, expr string }{
		{"a day with no total draws nothing", `[{"rig":"gastown","landed":4}], ` + gastown + `, 0, 8`},
		{"a day with no largest day draws nothing", `[{"rig":"gastown","landed":4}], ` + gastown + `, 4, 0`},
		{"a day with no counted series rig draws nothing", `[{"rig":"toolbox","landed":4}], ` + gastown + `, 4, 8`},
		{"a day with no rigs draws nothing", `[], ` + gastown + `, 4, 8`},
		{"a day with no rigs list draws nothing", `null, ` + gastown + `, 4, 8`},
		{"a series rig with a count of zero is not counted", `[{"rig":"gastown","landed":0}], ` + gastown + `, 4, 8`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := landingDayStackOf(t, newPageDOM(t), tc.expr); got != nil {
				t.Errorf("landingDayStack(%s) = %+v, want null", tc.expr, got)
			}
		})
	}
}

// rigLegend is the legend as a reader sees it: its class and one entry per rig.
type rigLegend struct {
	Class   string
	Entries []legendEntry
}

type legendEntry struct{ Tag, Swatch, Text string }

// The legend under the chart is one entry per series rig in series order: a b
// swatch in its color and its name with the window total; an empty series is null.
func TestLandingsRigLegend(t *testing.T) {
	t.Parallel()

	v, err := newPageDOM(t).vm.RunString(`JSON.stringify((function (l) {
  return {class: l.className, entries: l.children.__arr.map(function (s) {
    var sw = s.children.__arr[0];
    return {tag: sw.tagName, swatch: sw.style.background, text: s.textContent};
  })};
})(landingRigLegend([{"rig":"devops","color":"#3fb950","total":1},{"rig":"gastown","color":"#58a6ff","total":7}])))`)
	if err != nil {
		t.Fatalf("landingRigLegend: %v", err)
	}
	var got rigLegend
	if err := json.Unmarshal([]byte(v.String()), &got); err != nil {
		t.Fatalf("reading the legend: %v", err)
	}
	want := rigLegend{Class: "dlegend", Entries: []legendEntry{
		{"B", "#3fb950", "devops 1"}, {"B", "#58a6ff", "gastown 7"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("legend = %+v, want %+v", got, want)
	}

	for _, expr := range []string{"[]", "null", "undefined"} {
		v, err := newPageDOM(t).vm.RunString(`String(landingRigLegend(` + expr + `))`)
		if err != nil {
			t.Fatalf("landingRigLegend(%s): %v", expr, err)
		}
		if v.String() != "null" {
			t.Errorf("landingRigLegend(%s) = %s, want null", expr, v.String())
		}
	}
}
