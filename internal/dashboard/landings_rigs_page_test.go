package dashboard

import (
	"encoding/json"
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
