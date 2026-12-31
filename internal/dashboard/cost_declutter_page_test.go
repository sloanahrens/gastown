package dashboard

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The Cost panel's usage blocks are folds of their own: each closed on load with
// one line on its heading and money and tokens in separate columns. These tests
// run the page's own renderCost over a reading and read back what it drew.

// panelFoldState is one of a panel's folds as the page keeps it: whether it is
// closed, the line its heading shows while closed, and what a redraw set in the
// heading beside its title.
type panelFoldState struct {
	Closed  bool   `json:"closed"`
	Summary string `json:"summary"`
	Bits    string `json:"bits"`
}

// readPanelFold reads back the fold keyed key, failing when the page keeps none.
func readPanelFold(t *testing.T, dom *pageDOM, key string) panelFoldState {
	t.Helper()

	v, err := dom.vm.RunString(`JSON.stringify((() => {
		const f = folds.filter(x => x.key === ` + quoteJS(key) + `)[0];
		if (!f) return null;
		const sum = __find(__find(f.el, ":scope > h2"), ".foldsum");
		return {closed: f.closed, summary: sum ? sum.textContent : "", bits: panelFolds[` + quoteJS(key) + `].bits.textContent};
	})())`)
	if err != nil {
		t.Fatalf("reading the %s fold: %v", key, err)
	}
	if v.String() == "null" {
		t.Fatalf("the page keeps no %s fold", key)
	}
	var out panelFoldState
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading the %s fold: %v", key, err)
	}
	return out
}

// foldCount is how many folds the page keeps under key, so a test can tell a fold
// that was not drawn from one drawn twice.
func foldCount(t *testing.T, dom *pageDOM, key string) int {
	t.Helper()

	v, err := dom.vm.RunString(`folds.filter(x => x.key === ` + quoteJS(key) + `).length`)
	if err != nil {
		t.Fatalf("counting the %s fold: %v", key, err)
	}
	return int(v.ToInteger())
}

// panelFoldLines reads the lines a fold's body holds, each with its class and text.
func panelFoldLines(t *testing.T, dom *pageDOM, key string) []costLine {
	t.Helper()

	v, err := dom.vm.RunString(`JSON.stringify(panelFolds[` + quoteJS(key) + `].body.children.__arr.map(c => ({class: c.className, text: c.textContent, title: c.title})))`)
	if err != nil {
		t.Fatalf("reading the %s fold: %v", key, err)
	}
	var lines []costLine
	if err := json.Unmarshal([]byte(v.String()), &lines); err != nil {
		t.Fatalf("reading the %s fold: %v", key, err)
	}
	return lines
}

// panelFoldTables reads each table a fold's body holds as its rows of cell text.
func panelFoldTables(t *testing.T, dom *pageDOM, key string) [][][]string {
	t.Helper()

	v, err := dom.vm.RunString(`JSON.stringify(panelFolds[` + quoteJS(key) + `].body.children
		.__arr.filter(c => c.tagName === "TABLE")
		.map(tb => tb.children.__arr.map(r => r.children.__arr.map(x => x.textContent))))`)
	if err != nil {
		t.Fatalf("reading the %s tables: %v", key, err)
	}
	var tables [][][]string
	if err := json.Unmarshal([]byte(v.String()), &tables); err != nil {
		t.Fatalf("reading the %s tables: %v", key, err)
	}
	return tables
}

// usageReading is a Cost panel reading with every usage block drawn: a DeepSeek
// row and a Claude row, two top beads, one bead over twenty minutes, the Jev
// read, and the newest record ending just now.
func usageReading(now time.Time) map[string]any {
	return map[string]any{
		"spend":          spendReading(),
		"cost_providers": []any{deepSeekProvider(), jevProvider()},
		"jev_spend": map[string]any{
			"calls": 12, "usd": 3.6, "window": "24h",
			"top_caller": "placeholder-caller", "top_caller_calls": 5, "top_caller_usd": 1.5,
		},
		"usage": map[string]any{
			"as_of":  now.UTC().Format(time.RFC3339),
			"window": "24h",
			"by_class_model": []any{
				map[string]any{"class": "interactive", "model": "deepseek-chat", "calls": 300, "uncached": 1000000, "est_cost_usd": 0.42},
				map[string]any{"class": "work", "model": "claude-opus", "calls": 34, "uncached": 200000, "est_cost_usd": 0},
			},
			"top_beads": []any{
				map[string]any{"bead": "gt-hwpfq", "rig": "gastown", "class": "work", "wall_s": 1800, "uncached": 433800, "est_cost_usd": 0.5},
				map[string]any{"bead": "gt-small", "rig": "gastown", "class": "work", "wall_s": 60, "uncached": 2000, "est_cost_usd": 0},
			},
			"over20":     []any{map[string]any{"bead": "gt-slow", "rig": "gastown", "wall_s": 1500, "test_runs": 2, "failed_test_runs": 0}},
			"unmatched":  3,
			"incomplete": 1,
			"skipped":    2,
		},
	}
}

// The five usage folds start closed, each with one line on its heading; the
// Cost panel no longer draws the native details block they replace.
func TestCostPanelFoldsStartClosedWithOneLineSummaries(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	dom.call(t, "renderCost", usageReading(time.Now()))

	want := map[string]string{
		"cost.byclass":  "334 calls · 1.2M tokens",
		"cost.topbeads": "top gt-hwpfq 433.8k tokens",
		"cost.over20":   "1 bead in the last 48h",
		"cost.quality":  "1 incomplete · 2 skipped",
		"cost.jev":      "12 calls in 24h · top caller placeholder-caller (5 calls)",
	}
	for key, text := range want {
		got := readPanelFold(t, dom, key)
		if !got.Closed {
			t.Errorf("%s starts open, want closed", key)
		}
		if got.Summary != text {
			t.Errorf("%s summary = %q, want %q", key, got.Summary, text)
		}
	}

	v, err := dom.vm.RunString(`(() => { let n = 0; __walk(__byId["cost"], c => { if (c.tagName === "DETAILS") n++; }); return n; })()`)
	if err != nil {
		t.Fatalf("looking for a details block: %v", err)
	}
	if details := int(v.ToInteger()); details != 0 {
		t.Errorf("the Cost panel still draws %d details block(s), want none", details)
	}
}

// By class and model and Top beads each draw their dollars and their tokens in
// separate columns: Spend ($) holds an estimate or a dash, Tokens holds the count
// of every row, and no cell holds both.
func TestCostUnitsSplitDollarsFromTokens(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	dom.call(t, "renderCost", usageReading(time.Now()))

	spendCell := regexp.MustCompile(`^(est\. \$\d+\.\d{2}|–)$`)
	tokenCell := regexp.MustCompile(`^\d+(\.\d)?[kM]?$`)
	cases := []struct {
		key   string
		head  string
		width int
		rows  [][]string
	}{
		{"cost.byclass", "Class|Model|Calls|Spend ($)|Tokens", 5, [][]string{
			{"interactive", "deepseek-chat", "300", "est. $0.42", "1.0M"},
			{"work", "claude-opus", "34", "–", "200.0k"},
		}},
		{"cost.topbeads", "Bead|Class|Took|Spend ($)|Tokens", 5, [][]string{
			{"gt-hwpfq", "work", "30m", "est. $0.50", "433.8k"},
			{"gt-small", "work", "60s", "–", "2.0k"},
		}},
	}
	for _, tc := range cases {
		tables := panelFoldTables(t, dom, tc.key)
		if len(tables) != 1 {
			t.Fatalf("%s drew %d tables, want one", tc.key, len(tables))
		}
		if head := strings.Join(tables[0][0], "|"); head != tc.head {
			t.Errorf("%s columns = %q, want %q", tc.key, head, tc.head)
		}
		rows := tables[0][1:]
		if len(rows) != len(tc.rows) {
			t.Fatalf("%s rows = %v, want %v", tc.key, rows, tc.rows)
		}
		for i, row := range rows {
			if len(row) != tc.width {
				t.Fatalf("%s row %d has %d cells, want %d: %v", tc.key, i, len(row), tc.width, row)
			}
			if strings.Join(row, "|") != strings.Join(tc.rows[i], "|") {
				t.Errorf("%s row %d = %v, want %v", tc.key, i, row, tc.rows[i])
			}
			if spend, tokens := row[3], row[4]; !spendCell.MatchString(spend) || !tokenCell.MatchString(tokens) {
				t.Errorf("%s row %d: spend %q and tokens %q are not one dollar cell and one token cell", tc.key, i, spend, tokens)
			}
		}
	}
}

// The Data quality fold holds the three counts and the newest record's age, stale and
// coloured when old; the Jev fold holds the calls, window and top caller, and
// only a configured Jev reader has a fold at all.
func TestCostPanelDataQualityAndJevFolds(t *testing.T) {
	t.Parallel()

	now := time.Now()
	s := usageReading(now)
	s["usage"].(map[string]any)["as_of"] = now.Add(-5 * time.Hour).UTC().Format(time.RFC3339)
	dom := newPageDOM(t)
	dom.call(t, "renderCost", s)

	var scanned, counts bool
	for _, l := range panelFoldLines(t, dom, "cost.quality") {
		if l.Class == "empty warnc" && strings.HasPrefix(l.Text, "newest usage record ") && strings.HasSuffix(l.Text, "(stale)") {
			scanned = true
		}
		if l.Class == "empty" && l.Text == "1 incomplete · 2 skipped" {
			counts = true
		}
	}
	if !scanned || !counts {
		t.Errorf("data quality fold = %+v, want the stale record age and the three counts", panelFoldLines(t, dom, "cost.quality"))
	}

	jev := panelFoldLines(t, dom, "cost.jev")
	if len(jev) != 1 || jev[0].Text != "12 calls in 24h · top caller placeholder-caller (5 calls)" {
		t.Errorf("jev fold = %+v, want the calls, window and top caller line", jev)
	}

	// A configured Jev reader whose read failed says so in its fold.
	failed := usageReading(now)
	delete(failed, "jev_spend")
	dom = newPageDOM(t)
	dom.call(t, "renderCost", failed)
	if lines := panelFoldLines(t, dom, "cost.jev"); len(lines) != 1 || lines[0].Class != "badc" {
		t.Errorf("jev fold with a failed read = %+v, want one failure line", lines)
	}

	// A town with no Jev reader has neither a row nor a fold.
	unwired := usageReading(now)
	delete(unwired, "jev_spend")
	unwired["cost_providers"] = []any{deepSeekProvider()}
	dom = newPageDOM(t)
	dom.call(t, "renderCost", unwired)
	if n := foldCount(t, dom, "cost.jev"); n != 0 {
		t.Errorf("an unwired Jev reader drew %d jev folds, want none", n)
	}
}

// The Jev fold is the call line; the dollars ride on the Jev provider row of the
// table above it, from the same read, so the fold needs no money column of its
// own.
func TestCostJevFoldLeavesTheDollarsToTheProviderRow(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	dom.call(t, "renderCost", usageReading(time.Now()))

	v, err := dom.vm.RunString(`JSON.stringify((() => {
		const wrap = __byId["cost"].children.__arr.filter(c => c.className === "costscroll")[0];
		const t = wrap && wrap.children.__arr.filter(c => c.className === "costprov")[0];
		if (!t) return null;
		return t.children.__arr.slice(1).map(r => r.children.__arr.map(c => c.textContent)).filter(r => r[0] === "Jev");
	})())`)
	if err != nil {
		t.Fatalf("reading the provider rows: %v", err)
	}
	if v.String() == "null" {
		t.Fatal("the Cost panel drew no provider table")
	}
	var rows [][]string
	if err := json.Unmarshal([]byte(v.String()), &rows); err != nil {
		t.Fatalf("reading the provider rows: %v", err)
	}
	// Provider, Kind, Balance or plan, Today, Yesterday, 7-day avg, Last 1h, Last
	// 24h, Status: the Jev row's Today is its dollars spent.
	if len(rows) != 1 {
		t.Fatalf("provider rows = %v, want one Jev row", rows)
	}
	if got := rows[0][3]; got != "$0.50" {
		t.Errorf("the Jev row's Today = %q, want its dollars", got)
	}

	// The fold itself carries calls and the top caller, and no dollar figure.
	for _, l := range panelFoldLines(t, dom, "cost.jev") {
		if strings.Contains(l.Text, "$") {
			t.Errorf("jev fold line %q holds a dollar figure, want the dollars on the provider row", l.Text)
		}
	}
}

// With no Jev read yet, the Jev fold says the read has not happened, in the empty
// style; a failed read still draws as a fault.
func TestCostJevFoldSaysNotReadYet(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, why, class string
	}{
		{name: "never read", why: "the Jev spend has not been read yet", class: "empty"},
		{name: "read failed", why: "the Jev spend could not be read", class: "badc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := usageReading(time.Now())
			delete(s, "jev_spend")
			jev := jevProvider()
			jev["why"] = tc.why
			s["cost_providers"] = []any{deepSeekProvider(), jev}
			dom := newPageDOM(t)
			dom.call(t, "renderCost", s)

			lines := panelFoldLines(t, dom, "cost.jev")
			if len(lines) != 1 || lines[0].Text != tc.why || lines[0].Class != tc.class {
				t.Errorf("jev fold lines = %+v, want one %q line with class %q", lines, tc.why, tc.class)
			}
		})
	}
}

// A failed Jev read's fold draws the reason the read gave, in the fault style.
func TestCostJevFoldNamesWhyTheReadFailed(t *testing.T) {
	t.Parallel()

	s := usageReading(time.Now())
	delete(s, "jev_spend")
	s["reads"] = map[string]any{"jev_spend": map[string]any{"error": true, "why": "exit status 3"}}
	dom := newPageDOM(t)
	dom.call(t, "renderCost", s)

	const want = "the Jev spend could not be read: exit status 3"
	lines := panelFoldLines(t, dom, "cost.jev")
	if len(lines) != 1 || lines[0].Text != want || lines[0].Class != "badc" {
		t.Errorf("jev fold lines = %+v, want one %q line with class badc", lines, want)
	}
}

// A window with no usage, no top beads and no slow beads says so in each fold,
// and a scan that never ran says so instead of an age.
func TestCostPanelFoldsNameTheirEmptyStates(t *testing.T) {
	t.Parallel()

	s := map[string]any{
		"spend":          spendReading(),
		"cost_providers": []any{},
		"usage": map[string]any{
			"window":         "24h",
			"by_class_model": []any{},
			"top_beads":      []any{},
			"over20":         []any{},
		},
	}
	dom := newPageDOM(t)
	dom.call(t, "renderCost", s)

	want := map[string]string{
		"cost.byclass":  "no usage in the last 24h",
		"cost.topbeads": "no beads in the last 24h",
		"cost.over20":   "none in the last 48h",
	}
	for key, text := range want {
		lines := panelFoldLines(t, dom, key)
		if len(lines) != 1 || lines[0].Text != text {
			t.Errorf("%s = %+v, want the empty line %q", key, lines, text)
		}
	}
	quality := panelFoldLines(t, dom, "cost.quality")
	if len(quality) != 2 || quality[0].Class != "empty warnc" || quality[0].Text != "never scanned" || quality[1].Text != "0 incomplete · 0 skipped" {
		t.Errorf("data quality fold = %+v, want the never-scanned warning and the counts", quality)
	}
}
