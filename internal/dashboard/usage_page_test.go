package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The Usage pane draws the payload the hub holds: both kinds of spend, the
// over-twenty flag, and the named states for an unreadable, stale or never
// scanned set of records. The page is data-driven, so these tests hold the
// function's source to what it reads and writes.
func TestUsagePanelDrawsThePayload(t *testing.T) {
	t.Parallel()

	draw := pageFunc(t, "costUsage")
	for _, want := range []string{
		`function costUsage(box, u) {`,
		// A bead over twenty minutes is flagged in the page's warning style.
		`[r.bead, "warnc"]`,
		`r.test_runs + " runs, " + r.failed_test_runs + " failed"`,
		`const byClass = u.by_class_model || [], top = u.top_beads || [], over = u.over20 || [];`,
		`(u.incomplete || 0) + " incomplete · " + (u.skipped || 0) + " skipped"`,
	} {
		if !strings.Contains(draw, want) {
			t.Errorf("costUsage has no %q", want)
		}
	}

	// The usage part is drawn by the Cost panel, and no panel of its own is left.
	if cost := pageFunc(t, "renderCost"); !strings.Contains(cost, "costUsage(box, u)") {
		t.Error("the Cost panel does not draw the usage part")
	}
	if all := pageFunc(t, "renderAll"); !strings.Contains(all, "renderCost(state)") {
		t.Error("renderAll does not draw the Cost panel")
	}
	if !strings.Contains(string(indexHTML), `<section data-fold="cost"><h2>Cost <span class="r" id="costnote"></span></h2><div class="body" id="cost"></div></section>`) {
		t.Error("the Cost section is not the markup its neighbours are")
	}
}

// An unreadable record set, a stale scan and a scan that never ran each say so
// in words, and an unreadable set is never drawn as an empty list.
func TestUsagePanelNamesItsStates(t *testing.T) {
	t.Parallel()

	draw := pageFunc(t, "costUsage")
	for _, want := range []string{
		`if (u.unavailable) {`,
		`box.append(el("div", "badc", "usage records unreadable"))`,
		`el("div", "empty warnc", "never scanned")`,
		`"newest usage record " + age(u.as_of) + " ago" + (old ? " (stale)" : "")`,
	} {
		if !strings.Contains(draw, want) {
			t.Errorf("costUsage has no %q", want)
		}
	}

	// The unavailable branch returns before any list is drawn.
	branch := draw[strings.Index(draw, `if (u.unavailable) {`):]
	if ret, list := strings.Index(branch, "return;"), strings.Index(branch, "const byClass"); ret < 0 || list < 0 || ret > list {
		t.Error("an unreadable record set falls through to the lists")
	}

	// Stale is three hours.
	if !strings.Contains(string(indexHTML), `const USAGE_STALE_SEC = 3 * 3600;`) {
		t.Error("the stale threshold is not three hours")
	}
	if !strings.Contains(draw, `> USAGE_STALE_SEC`) {
		t.Error("costUsage does not compare the record's age with the stale threshold")
	}
}

// The Data quality fold ages the newest usage record, not a retired scan: a
// recent stamp draws without the stale mark, and one past three hours draws
// with it in the warning colour (gt-ncc4b2).
func TestUsageStampNamesTheNewestRecord(t *testing.T) {
	t.Parallel()

	// No line of the pane still calls the stamp a scan's.
	if draw := pageFunc(t, "costUsage"); strings.Contains(draw, "last scanned") {
		t.Error("costUsage still words the stamp as a scan's")
	}

	const prefix = "newest usage record "
	for _, tc := range []struct {
		name, class, suffix string
		back                time.Duration
	}{
		{"a recent record is not stale", "empty", " ago", time.Minute},
		{"a record older than three hours is stale", "empty warnc", " ago (stale)", 5 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := time.Now()
			s := usageReading(now)
			s["usage"].(map[string]any)["as_of"] = now.Add(-tc.back).UTC().Format(time.RFC3339)
			dom := newPageDOM(t)
			dom.call(t, "renderCost", s)
			lines := panelFoldLines(t, dom, "cost.quality")
			var stamp *costLine
			for i := range lines {
				if strings.HasPrefix(lines[i].Text, prefix) {
					stamp = &lines[i]
				}
			}
			if stamp == nil {
				t.Fatalf("data quality fold = %+v, want a line starting %q", lines, prefix)
			}
			if stamp.Class != tc.class {
				t.Errorf("stamp class = %q, want %q", stamp.Class, tc.class)
			}
			if !strings.HasSuffix(stamp.Text, tc.suffix) {
				t.Errorf("stamp = %q, want it to end %q", stamp.Text, tc.suffix)
			}
		})
	}
}

// The Data quality fold drops the retired scan's unmatched count even when the
// usage state carries it; the summary and its line hold the other two (gt-nxkvvw).
func TestUsageQualityHasNoUnmatched(t *testing.T) {
	t.Parallel()

	s := usageReading(time.Now())
	u := s["usage"].(map[string]any)
	u["unmatched"], u["incomplete"], u["skipped"] = 3, 1, 2
	dom := newPageDOM(t)
	dom.call(t, "renderCost", s)

	const want = "1 incomplete · 2 skipped"
	if got := readPanelFold(t, dom, "cost.quality").Summary; got != want {
		t.Errorf("data quality summary = %q, want %q", got, want)
	}
	lines := panelFoldLines(t, dom, "cost.quality")
	var counted bool
	for _, l := range lines {
		if strings.Contains(l.Text, "unmatched") {
			t.Errorf("data quality line = %q, want no unmatched count", l.Text)
		}
		counted = counted || l.Text == want
	}
	if !counted {
		t.Errorf("data quality fold = %+v, want the line %q", lines, want)
	}
}

// Each usage block is a fold of its own under its own key, drawn into the Cost
// panel, so the viewer's choice for each is kept across redraws the way the
// chart folds' is: no single details block holds them all.
func TestUsagePanelBlocksAreFoldsUnderTheirOwnKeys(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	dom.call(t, "renderCost", usageReading(time.Now()))
	v, err := dom.vm.RunString(`JSON.stringify((() => { const out = []; __walk(__byId["cost"], c => { if (c.tagName === "SECTION" && c.dataset.fold) out.push(c.dataset.fold); }); return out; })())`)
	if err != nil {
		t.Fatalf("reading the Cost panel's folds: %v", err)
	}
	var keys []string
	if err := json.Unmarshal([]byte(v.String()), &keys); err != nil {
		t.Fatalf("reading the Cost panel's folds: %v", err)
	}
	want := []string{"cost.byclass", "cost.topbeads", "cost.over20", "cost.quality", "cost.jev"}
	if strings.Join(keys, "|") != strings.Join(want, "|") {
		t.Errorf("Cost panel folds = %v, want one per usage block: %v", keys, want)
	}
}

// A bead id, a model name and a rig are text, and a tag in them shows as that
// text and never as markup.
func TestUsagePanelSetsNoMarkup(t *testing.T) {
	t.Parallel()

	draw := pageFunc(t, "costUsage")
	for _, bad := range []string{"innerHTML", "insertAdjacentHTML", "outerHTML", "document.write"} {
		if strings.Contains(draw, bad) {
			t.Errorf("costUsage uses %s", bad)
		}
	}
	// Every cell is built through el(), which writes textContent, in the table
	// helper the Usage part and the om review panel's rework fold share.
	if !strings.Contains(draw, `const table = panelTable;`) {
		t.Error("costUsage does not draw its tables through panelTable")
	}
	cells := pageFunc(t, "panelTable")
	if !strings.Contains(cells, `const td = el("td", cls || "", text);`) || !strings.Contains(cells, "tr.append(td)") {
		t.Error("panelTable does not draw its cells through el()")
	}
	for _, bad := range []string{"innerHTML", "insertAdjacentHTML", "outerHTML", "document.write"} {
		if strings.Contains(cells, bad) {
			t.Errorf("costTable uses %s", bad)
		}
	}
}

// The Cost panel no longer draws a Deep reviews fold, even when the reading it
// is drawn from still carries the deep review state and its runs, so the block
// is gone from the pane rather than merely empty. The usage folds around it are
// drawn as before (gt-m3r1vv).
func TestCostPaneHasNoDeepReviewFold(t *testing.T) {
	t.Parallel()

	now := time.Now()
	reading := usageReading(now)
	// The deep review state and its runs are kept on purpose: the page must draw no
	// fold from them, so the test shows nothing reads them.
	reading["deepreview"] = map[string]any{
		"schedules": []any{map[string]any{"name": "deep-review-slice", "next": "in 3h"}},
	}
	reading["usage"].(map[string]any)["deep_review_runs"] = []any{
		map[string]any{"bead": "gt-dr1", "end": now.Add(-4 * 24 * time.Hour).UTC().Format(time.RFC3339), "wall_s": 600, "uncached": 90000, "subagent_share": 0.4},
	}
	dom := newPageDOM(t)
	dom.call(t, "renderCost", reading)

	for _, tc := range []struct {
		name  string
		key   string
		folds int
	}{
		{"the deep reviews fold is gone even with runs", "cost.deepreview", 0},
		{"by class and model is still drawn", "cost.byclass", 1},
		{"top beads is still drawn", "cost.topbeads", 1},
		{"over twenty minutes is still drawn", "cost.over20", 1},
		{"data quality is still drawn", "cost.quality", 1},
		{"jev spend is still drawn", "cost.jev", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := foldCount(t, dom, tc.key); got != tc.folds {
				t.Errorf("%s folds = %d, want %d", tc.key, got, tc.folds)
			}
		})
	}
}
