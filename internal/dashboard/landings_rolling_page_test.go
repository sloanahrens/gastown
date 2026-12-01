package dashboard

import (
	"testing"
	"time"
)

// rollingTrendReading's buckets hold 5 landings and 1 rejection; landed and
// rejected are the feed's rolling 24 hour counts, or nil for an older feed
// that carries none (gt-xwpct3).
func rollingTrendReading(landed, rejected any) map[string]any {
	hour := func(i int) string { return velocityPaneHour(i).Format(time.RFC3339) }
	trend := map[string]any{"hours": []map[string]any{
		{"hour": hour(0), "landed": 3, "rejected": 1},
		{"hour": hour(1), "landed": 2, "rejected": 0},
	}}
	if landed != nil {
		trend["landed_24h"], trend["rejected_24h"] = landed, rejected
	}
	return map[string]any{"trend": trend}
}

// drawnBars reads the per-hour chart as "columns/landed/rejected".
func drawnBars(t *testing.T, p *pageDOM) string {
	t.Helper()

	v, err := p.vm.RunString(`(function () {
  var t = document.getElementById("trend"), n = [0, 0, 0];
  (function w(e) { for (const c of (e.children || [])) {
    if (__cls(c, "hbar")) n[0]++; if (__cls(c, "hok")) n[1]++; if (__cls(c, "hrej")) n[2]++; w(c);
  } })(t);
  return n.join("/");
})()`)
	if err != nil {
		t.Fatalf("reading the drawn per-hour bars: %v", err)
	}
	return v.String()
}

// The strip, the Landings header and the landed, rejected, per-hour and
// first-pass figures show the feed's rolling 24 hours, not the buckets'
// clock-hour sum, and the per-hour figure is that count over 24; a feed that
// carries no counts reads the buckets, and the bars are the buckets' shape in
// both readings (gt-xwpct3, gt-ptyj8h).
func TestLandingsShowsRollingCounts(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name             string
		landed, rejected any
		figures          map[string]string
		note, strip      string
	}{
		{"rolling figures", 9, 4, map[string]string{"landed": "9", "landings/h 24h": "0.4", "rejected": "4", "attempts landed": "69%"}, "9 landed · 4 rejected · 0 queued", "9"},
		{"buckets when the feed carries no counts", nil, nil, map[string]string{"landed": "5", "landings/h 24h": "0.2", "rejected": "1", "attempts landed": "83%"}, "5 landed · 1 rejected · 0 queued", "5"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			p := newPageDOM(t)
			p.call(t, "renderTrend", rollingTrendReading(c.landed, c.rejected))
			row := readFigureRow(t, p)
			for label, want := range c.figures {
				if got := figureNamed(t, row, label).Value; got != want {
					t.Errorf("%s reads %q, want %q", label, got, want)
				}
			}
			if got := p.element(t, "trendnote").Text; got != c.note {
				t.Errorf("the Landings header reads %q, want %q", got, c.note)
			}
			if got := drawnBars(t, p); got != "2/2/1" {
				t.Errorf("the per-hour bars read %s, want the buckets' 2 columns, 2 landed, 1 rejected", got)
			}
			p.call(t, "renderStrip", rollingTrendReading(c.landed, c.rejected))
			if got := p.cellWithText(t, "strip", c.strip); got.Text != c.strip || got.Class != "v" {
				t.Errorf("the strip draws %+v, want a landed/24h fact reading %q", got, c.strip)
			}
		})
	}
}
