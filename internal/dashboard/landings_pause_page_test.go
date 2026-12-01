package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
)

// The Landings pane names the overseer's landing hold above its rows, and a
// pause alone is reason to show the section (gt-ckc93z).
func TestLandingsPaneNamesALandingPause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		paused     map[string]any
		wantHidden bool
		wantText   string
	}{
		{
			name:     "a pause names its reason and says polecats keep working",
			paused:   map[string]any{"reason": "overseer: drain the queue"},
			wantText: "landings paused: overseer: drain the queue (polecats keep working)",
		},
		{
			name:     "a pause that could not be read says so",
			paused:   map[string]any{"unknown": true},
			wantText: "landings pause unknown: the health report could not be read",
		},
		{
			name:       "no pause and nothing to draw hides the section",
			wantHidden: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			trend := map[string]any{"hours": []any{}, "stages": []any{}, "recent": []any{}}
			if tc.paused != nil {
				trend["landings_paused"] = tc.paused
			}
			hidden, text := renderLandingsPane(t, trend)
			if hidden != tc.wantHidden {
				t.Errorf("section hidden = %v, want %v", hidden, tc.wantHidden)
			}
			// The body also holds the Polecats section's header, so the note is
			// found inside the text rather than matched whole.
			if tc.wantText != "" && !strings.Contains(text, tc.wantText) {
				t.Errorf("pane text = %q, want it to show %q", text, tc.wantText)
			}
		})
	}
}

// The Landings pane draws one warning line naming the inputs its figures could
// not read, as a direct line of the body above the figures head, and its header
// note carries the same words (gt-5yls2k). A trend with no unread input draws none.
func TestLandingsUnreadWarning(t *testing.T) {
	t.Parallel()
	hours := []any{map[string]any{"hour": "2026-12-01T10:00:00Z", "landed": 1, "rejected": 0}}
	for _, tc := range []struct {
		name   string
		hours  []any
		unread any
		want   string
	}{
		{"unread entries draw one line naming each", hours, []any{"daemon log", "queue"}, "figures incomplete, could not read: daemon log, queue"},
		{"unread with no figures still shows the section", []any{}, []any{"daemon log"}, "figures incomplete, could not read: daemon log"},
		{"no unread field draws no line", hours, nil, ""},
		{"an empty unread list draws no line", hours, []any{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			trend := map[string]any{"hours": tc.hours, "stages": []any{}, "recent": []any{}}
			if tc.unread != nil {
				trend["unread"] = tc.unread
			}
			got := readLandingsUnread(t, trend)
			if tc.want == "" {
				if len(got.Lines) != 0 || strings.Contains(got.Head, "figures incomplete") {
					t.Errorf("drew lines %+v, header %q: want no unread words", got.Lines, got.Head)
				}
				return
			}
			if got.Hidden || len(got.Lines) != 1 || got.Lines[0].Text != tc.want || !strings.Contains(got.Lines[0].Class, "warnc") {
				t.Errorf("hidden %v, unread lines %+v: want the section shown with one warning line %q", got.Hidden, got.Lines, tc.want)
			}
			if !strings.Contains(got.Head, tc.want) {
				t.Errorf("header note = %q, want it to carry %q", got.Head, tc.want)
			}
		})
	}
}

// landingsUnread is what a test reads back from the Landings pane: whether its
// section is hidden, the header note, and each body line naming unread inputs.
type landingsUnread struct {
	Hidden bool   `json:"hidden"`
	Head   string `json:"head"`
	Lines  []struct {
		Text  string `json:"text"`
		Class string `json:"class"`
	} `json:"lines"`
}

// readLandingsUnread draws the Landings body for a trend. Only the body's direct
// children are read, so a line inside the collapsible figures head is not found.
func readLandingsUnread(t *testing.T, trend map[string]any) landingsUnread {
	t.Helper()
	data, err := json.Marshal(map[string]any{"trend": trend})
	if err != nil {
		t.Fatal(err)
	}
	// The JSON round trip gives the page real arrays, which Array.isArray reads.
	var st map[string]any
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	p := newPageDOM(t)
	p.call(t, "renderTrend", st)
	v, err := p.vm.RunString(`JSON.stringify({
		hidden: document.getElementById("trendsec").hidden,
		head: document.getElementById("trendnote").textContent,
		lines: Array.from(document.getElementById("trend").children).filter(c => String(c.textContent).indexOf("figures incomplete") >= 0)
			.map(c => ({text: c.textContent, class: c.className}))
	})`)
	if err != nil {
		t.Fatal(err)
	}
	var out landingsUnread
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// renderLandingsPane draws the Landings body for a trend in the page harness and
// reads back whether its section is hidden and the body's text.
func renderLandingsPane(t *testing.T, trend map[string]any) (hidden bool, text string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"trend": trend})
	if err != nil {
		t.Fatal(err)
	}
	var st map[string]any
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	p := newPageDOM(t)
	p.call(t, "renderTrend", st)
	v, err := p.vm.RunString(`JSON.stringify({hidden: document.getElementById("trendsec").hidden, text: document.getElementById("trend").textContent})`)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Hidden bool   `json:"hidden"`
		Text   string `json:"text"`
	}
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatal(err)
	}
	return out.Hidden, out.Text
}
