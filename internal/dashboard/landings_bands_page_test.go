package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
)

// landingsBandKid is one element the estimate-band block drew.
type landingsBandKid struct {
	Class string `json:"class"`
	Text  string `json:"text"`
	Kids  int    `json:"kids"`
}

// landingsBandsBlock draws estimateBandRows over one Mango state and reads back
// its text and elements; false means the function drew nothing.
func landingsBandsBlock(t *testing.T, state any) (string, []landingsBandKid, bool) {
	t.Helper()

	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encoding the Mango state: %v", err)
	}
	dom := newPageDOM(t)
	v, err := dom.vm.RunString(`(() => {
		const b = estimateBandRows(` + string(raw) + `);
		if (!b) return "null";
		return JSON.stringify({text: b.textContent, kids: b.children.__arr.filter(c => c.nodeType !== 3).map(c => ({class: c.className || "", text: c.textContent, kids: c.children ? c.children.length : 0}))});
	})()`)
	if err != nil {
		t.Fatalf("drawing the estimate-band block: %v", err)
	}
	if v.String() == "null" {
		return "", nil, false
	}
	var out struct {
		Text string            `json:"text"`
		Kids []landingsBandKid `json:"kids"`
	}
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading the estimate-band block: %v", err)
	}
	return out.Text, out.Kids, true
}

// landingsBandsState is the Mango panel the hub hands the page.
func landingsBandsState(state string, bands ...map[string]any) map[string]any {
	return map[string]any{"state": state, "note": state, "estimate_bands": bands}
}

// landingsBandsFive is a fresh panel with five bands, the last thin.
func landingsBandsFive() map[string]any {
	return landingsBandsState(MangoFresh,
		mangoBandRow("3 to 4", 12, 0.083, 0, false),
		mangoBandRow("5", 40, 0.10, 0.05, false),
		mangoBandRow("6 to 8", 34, 0.125, 0.0625, false),
		mangoBandRow("9 to 12", 21, 0.25, 0.20, false),
		mangoBandRow("13+", 3, 0.333, 0, true),
	)
}

// The block draws its title and one row per band with whole percents (gt-ymqctj).
func TestLandingsBandsDrawsTheBands(t *testing.T) {
	t.Parallel()

	_, kids, drawn := landingsBandsBlock(t, landingsBandsFive())
	if !drawn {
		t.Fatal("estimateBandRows draws nothing for a fresh panel with five bands")
	}
	const title = "rejected before landing and overrun stops, by estimate (last 28 days)"
	if len(kids) != 6 {
		t.Fatalf("the block draws %d elements, want a title and five band rows: %+v", len(kids), kids)
	}
	if kids[0].Text != title {
		t.Errorf("the block's first line = %q, want the title %q", kids[0].Text, title)
	}
	rows := kids[1:]
	want := []string{
		"3 to 4 · 12 landings · rejected 8% · overrun 0%",
		"5 · 40 landings · rejected 10% · overrun 5%",
		"6 to 8 · 34 landings · rejected 13% · overrun 6%",
		"9 to 12 · 21 landings · rejected 25% · overrun 20%",
		"13+ · 3 landings · rejected 33% · overrun 0%",
	}
	for i, w := range want {
		if !strings.HasPrefix(rows[i].Text, w) {
			t.Errorf("band row %d = %q, want it to start %q", i, rows[i].Text, w)
		}
	}
}

// A band too thin for its shares to read is dimmed and says why (gt-ymqctj).
func TestLandingsBandsThinBandDimmed(t *testing.T) {
	t.Parallel()

	_, kids, drawn := landingsBandsBlock(t, landingsBandsFive())
	if !drawn {
		t.Fatal("estimateBandRows draws nothing for a fresh panel with five bands")
	}
	thin := kids[len(kids)-1]
	if !strings.Contains(thin.Class, "dmute") {
		t.Errorf("the thin band's row is not dimmed: class %q", thin.Class)
	}
	if !strings.Contains(thin.Text, "few landings") {
		t.Errorf("the thin band's row does not say it has too few landings: %q", thin.Text)
	}
}

// The figures carry no colour verdict, and only the thin row is dimmed (gt-ymqctj).
func TestLandingsBandsFiguresArePlain(t *testing.T) {
	t.Parallel()

	_, kids, drawn := landingsBandsBlock(t, landingsBandsFive())
	if !drawn {
		t.Fatal("estimateBandRows draws nothing for a fresh panel with five bands")
	}
	for i, row := range kids[1:] {
		if strings.Contains(row.Class, "warnc") || strings.Contains(row.Class, "badc") {
			t.Errorf("band row %d carries a colour verdict: class %q", i, row.Class)
		}
		if i < len(kids)-2 && strings.Contains(row.Class, "dmute") {
			t.Errorf("the judged band row %d is dimmed: class %q", i, row.Class)
		}
	}
}

// No panel, an error, a missing panel, or no landings draws no block (gt-ymqctj).
func TestLandingsBandsDrawsNothing(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		state any
	}{
		{"the state has no Mango panel", nil},
		{"the panel is an error", landingsBandsState(MangoError, mangoBandRow("5", 10, 0.1, 0, false))},
		{"the panel is missing", landingsBandsState(MangoMissing, mangoBandRow("5", 10, 0.1, 0, false))},
		{"the panel has no bands", landingsBandsState(MangoFresh)},
		{"no band has landings", landingsBandsState(MangoFresh, mangoBandRow("5", 0, 0, 0, false), mangoBandRow("6 to 8", 0, 0, 0, true))},
	}
	for _, tc := range cases {
		if _, _, drawn := landingsBandsBlock(t, tc.state); drawn {
			t.Errorf("%s draws an estimate-band block, want none", tc.name)
		}
	}
}

// A stale analysis still draws its bands and names its age beside the title (gt-ymqctj).
func TestLandingsBandsStaleNote(t *testing.T) {
	t.Parallel()

	_, kids, drawn := landingsBandsBlock(t, landingsBandsState(MangoStale, mangoBandRow("5", 10, 0.1, 0, false)))
	if !drawn {
		t.Fatal("a stale panel with a band draws nothing")
	}
	if len(kids) < 2 || kids[1].Text != "analysis stale" {
		t.Errorf("the stale block does not carry its note: %+v", kids)
	}
}

// A band name carrying markup renders as its text, not as markup (gt-ymqctj).
func TestLandingsBandsBandNameIsText(t *testing.T) {
	t.Parallel()

	raw, err := json.Marshal(landingsBandsState(MangoFresh, mangoBandRow("<b>x</b>", 10, 0.1, 0, false)))
	if err != nil {
		t.Fatalf("encoding the Mango state: %v", err)
	}
	dom := newPageDOM(t)
	v, err := dom.vm.RunString(`(() => {
		const b = estimateBandRows(` + string(raw) + `);
		if (!b) return "null";
		const row = b.children.__arr.filter(c => c.nodeType !== 3 && (" " + c.className + " ").indexOf(" ebrow ") >= 0)[0];
		const name = row.children.__arr.filter(c => c.nodeType !== 3)[0];
		return JSON.stringify({text: name.textContent, kids: name.children.length});
	})()`)
	if err != nil {
		t.Fatalf("drawing the estimate-band block: %v", err)
	}
	var name struct {
		Text string `json:"text"`
		Kids int    `json:"kids"`
	}
	if err := json.Unmarshal([]byte(v.String()), &name); err != nil {
		t.Fatalf("reading the band name: %v", err)
	}
	if name.Text != "<b>x</b>" {
		t.Errorf("the band name reads %q, want the markup as text", name.Text)
	}
	if name.Kids != 0 {
		t.Errorf("the band name holds %d child elements, want none: it was drawn as markup", name.Kids)
	}
}
