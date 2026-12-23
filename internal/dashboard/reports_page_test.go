package dashboard

import (
	"encoding/json"
	"testing"
)

// reportsPart is one element a Reports row drew; text nodes are not parts.
type reportsPart struct{ Tag, Text, Href, Target, Rel string }

// drawReports runs renderReports over the state JSON and reads back the header
// note and each row's elements in the order drawn.
func drawReports(t *testing.T, state string) (string, [][]reportsPart) {
	t.Helper()

	var s map[string]any
	var rows [][]reportsPart
	if err := json.Unmarshal([]byte(state), &s); err != nil {
		t.Fatalf("the test state is not JSON: %v", err)
	}
	dom := newPageDOM(t)
	dom.call(t, "renderReports", s)
	js := `JSON.stringify(__byId["reports"].children.__arr.map(r => r.children.__arr.filter(c => c.tagName).map(c => ({tag: c.tagName.toLowerCase(), text: c.textContent, href: c.href || "", target: c.target || "", rel: c.rel || ""}))))`
	if err := json.Unmarshal([]byte(pageExpr(t, dom, js)), &rows); err != nil {
		t.Fatalf("reading the Reports rows: %v", err)
	}
	return dom.element(t, "reportsnote").Text, rows
}

// The Reports section starts closed on a fresh load; its note counts the birds
// and the pages to open, topic pages included, and a state with no rows reads
// "no reports".
func TestReportsPanelClosedWithCounts(t *testing.T) {
	t.Parallel()

	wantFold(t, newPageDOM(t).fold(t, "reports"), "reports", true)
	note, rows := drawReports(t, `{"birds":[{"bird":"wren","has_page":true,"has_prev":true},{"bird":"finch","has_prev":true},{"bird":"heron","has_page":true,"pages":[{"name":"status.html","title":"Status"},{"name":"audit.html","title":""}]}]}`)
	if len(rows) != 3 || note != "3 birds · 6 pages" || rows[0][0].Text != "wren" || rows[1][0].Text != "finch" || rows[2][0].Text != "heron" {
		t.Errorf("the note reads %q and the rows draw %+v, want \"3 birds · 6 pages\" with wren, finch, heron in order", note, rows)
	}
	if note, rows := drawReports(t, `{}`); note != "no reports" || len(rows) != 0 {
		t.Errorf("a state with no rows reads %q with %d rows, want \"no reports\" and none", note, len(rows))
	}
}

// A bird with a daily page is its name as a link to that page, in a new tab with
// rel noopener. A bird without one, or a name outside the reader's shape, is text.
func TestReportsPanelNameLinksToDaily(t *testing.T) {
	t.Parallel()

	_, rows := drawReports(t, `{"birds":[{"bird":"wren","has_page":true},{"bird":"finch"},{"bird":"Bad_Name","has_page":true},{"bird":"../escape","has_page":true}]}`)
	want := reportsPart{Tag: "a", Text: "wren", Href: "/birds/wren/daily.html", Target: "_blank", Rel: "noopener"}
	if len(rows) != 4 || len(rows[0]) != 1 || rows[0][0] != want {
		t.Fatalf("a bird with a daily page draws %+v, want one link %+v", rows, want)
	}
	for i, name := range []string{"finch", "Bad_Name", "../escape"} {
		if got := rows[i+1]; len(got) != 1 || got[0].Tag != "span" || got[0].Text != name || got[0].Href != "" {
			t.Errorf("%q draws %+v, want its name as plain text with no link", name, got)
		}
	}
}

// The yesterday link follows the name on a row whose bird has a yesterday page,
// opened as the daily link is. A name outside the reader's shape gets none.
func TestReportsPanelYesterdayOnlyWithPrev(t *testing.T) {
	t.Parallel()

	_, rows := drawReports(t, `{"birds":[{"bird":"wren","has_page":true,"has_prev":true},{"bird":"heron","has_page":true},{"bird":"Bad_Name","has_prev":true}]}`)
	want := reportsPart{Tag: "a", Text: "yesterday", Href: "/birds/wren/daily.prev.html", Target: "_blank", Rel: "noopener"}
	if len(rows) != 3 || len(rows[0]) != 2 || rows[0][1] != want {
		t.Fatalf("a bird with a yesterday page draws %+v, want the link %+v after its name", rows, want)
	}
	if len(rows[1]) != 1 || len(rows[2]) != 1 {
		t.Errorf("rows without a yesterday link draw %+v, want each name alone", rows[1:])
	}
}

// A bird's topic pages follow its daily and yesterday links, one link each in the
// order the row gives them. Each is titled by its title, or by its name when the
// title is empty, and opens in a new tab with rel noopener.
func TestReportsPanelTopicLinks(t *testing.T) {
	t.Parallel()

	_, rows := drawReports(t, `{"birds":[{"bird":"wren","has_page":true,"has_prev":true,"pages":[{"name":"status.html","title":"Status"},{"name":"audit-2.html","title":""},{"name":"cycle-1.html","title":"Cycle one"}]}]}`)
	want := []reportsPart{
		{Tag: "a", Text: "wren", Href: "/birds/wren/daily.html", Target: "_blank", Rel: "noopener"},
		{Tag: "a", Text: "yesterday", Href: "/birds/wren/daily.prev.html", Target: "_blank", Rel: "noopener"},
		{Tag: "a", Text: "Status", Href: "/birds/wren/status.html", Target: "_blank", Rel: "noopener"},
		{Tag: "a", Text: "audit-2.html", Href: "/birds/wren/audit-2.html", Target: "_blank", Rel: "noopener"},
		{Tag: "a", Text: "Cycle one", Href: "/birds/wren/cycle-1.html", Target: "_blank", Rel: "noopener"},
	}
	if len(rows) != 1 || len(rows[0]) != len(want) {
		t.Fatalf("the row draws %+v, want %d elements %+v", rows, len(want), want)
	}
	for i := range want {
		if rows[0][i] != want[i] {
			t.Errorf("element %d draws %+v, want %+v", i, rows[0][i], want[i])
		}
	}
}

// A topic page whose name is outside the reader's shape, or is daily.html, draws
// its title as plain text with no link, as a name outside the shape does.
func TestReportsPanelTopicBadNames(t *testing.T) {
	t.Parallel()

	_, rows := drawReports(t, `{"birds":[{"bird":"wren","pages":[{"name":"daily.html","title":"Daily"},{"name":"Bad.html","title":""},{"name":"../x.html","title":""},{"name":"-lead.html","title":"Lead"},{"name":"notes.txt","title":"Text"},{"name":"cycle.html.bak","title":"Bak"}]}]}`)
	want := []string{"Daily", "Bad.html", "../x.html", "Lead", "Text", "Bak"}
	if len(rows) != 1 || len(rows[0]) != len(want)+1 {
		t.Fatalf("the row draws %+v, want the name and %d plain topic titles", rows, len(want))
	}
	for i, text := range want {
		if got := rows[0][i+1]; got.Tag != "span" || got.Text != text || got.Href != "" {
			t.Errorf("topic %q draws %+v, want its title as plain text with no link", text, got)
		}
	}
}
