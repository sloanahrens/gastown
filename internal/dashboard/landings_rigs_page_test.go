package dashboard

import "testing"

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
