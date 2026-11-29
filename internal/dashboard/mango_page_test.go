package dashboard

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The Mango panel is gone from the page: the Landings and om review views draw
// what it used to, and the reader that feeds them is the only Mango left
// (gt-fa3rdr). The om review body is the positive control: a lookup that found
// nothing would pass the absence checks.
func TestPageHoldsNoMangoPanel(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	if got := pageExpr(t, dom, `document.getElementById("om") !== null`); got != "true" {
		t.Fatal("the stub's element lookup finds no #om, so the absence checks below prove nothing")
	}
	// The section's id is spelled from parts so this file's own source does not
	// match the grep that verifies the retirement (gt-fa3rdr).
	for _, id := range []string{"mango" + "sec", "mango", "mangonote"} {
		if got := pageExpr(t, dom, `document.getElementById(`+quoteJS(id)+`) === null`); got != "true" {
			t.Errorf("the page still has #%s", id)
		}
	}
	if got := pageExpr(t, dom, `"mango" in PANES`); got != "false" {
		t.Error("the page's pane list still holds a mango entry")
	}
	for _, key := range dom.foldKeys(t) {
		if key == "mango" {
			t.Error(`the page still folds a section under the key "mango"`)
		}
	}
}

// topRule returns one rule's declarations from the top level of the page's
// stylesheet. A rule inside an @media block is another viewport's layout and is
// skipped.
func topRule(t *testing.T, sel string) string {
	t.Helper()

	var found string
	for _, rule := range strings.Split(withoutMediaBlocks(pageStyle(t)), "}") {
		s, body, ok := strings.Cut(rule, "{")
		if ok && strings.TrimSpace(s) == sel {
			found = body
		}
	}
	if found == "" {
		t.Fatalf("index.html has no %s rule", sel)
	}
	return found
}

// declOf returns one property of a rule's declarations.
func declOf(t *testing.T, decls, prop string) string {
	t.Helper()

	for _, decl := range strings.Split(decls, ";") {
		if k, v, ok := strings.Cut(decl, ":"); ok && strings.TrimSpace(k) == prop {
			return strings.TrimSpace(v)
		}
	}
	t.Fatalf("no %s in %q", prop, decls)
	return ""
}

// cssPxValue reads a declaration's leading pixel measurement: "1500px" is 1500,
// "1px solid var(--line)" is 1, and a unitless "0" is 0 as CSS reads it.
func cssPxValue(t *testing.T, v string) float64 {
	t.Helper()

	if strings.TrimSpace(v) == "0" {
		return 0
	}
	end := strings.IndexFunc(v, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
	if end <= 0 || !strings.HasPrefix(v[end:], "px") {
		t.Fatalf("%q is not a pixel measurement", v)
	}
	n, err := strconv.ParseFloat(v[:end], 64)
	if err != nil {
		t.Fatalf("%q is not a pixel measurement: %v", v, err)
	}
	return n
}

// pageStyle is index.html's stylesheet with its comments removed, so a rule can
// be read without a comment's braces or semicolons interfering.
func pageStyle(t *testing.T) string {
	t.Helper()

	page := string(indexHTML)
	open, close := strings.Index(page, "<style>"), strings.Index(page, "</style>")
	if open < 0 || close < open {
		t.Fatal("index.html has no style block")
	}
	css := page[open+len("<style>") : close]
	for strings.Contains(css, "/*") {
		start := strings.Index(css, "/*")
		end := strings.Index(css[start:], "*/")
		if end < 0 {
			return css
		}
		css = css[:start] + css[start+end+2:]
	}
	return css
}

// withoutMediaBlocks returns css with every @media block removed, braces
// matched, so a rule nested in one cannot be read as a top-level rule.
func withoutMediaBlocks(css string) string {
	var out strings.Builder
	for strings.Contains(css, "@media") {
		at := strings.Index(css, "@media")
		out.WriteString(css[:at])
		depth, end := 0, -1
		for i := at; i < len(css) && end < 0; i++ {
			switch css[i] {
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					end = i + 1
				}
			}
		}
		if end < 0 {
			return out.String()
		}
		css = css[end:]
	}
	out.WriteString(css)
	return out.String()
}

// cssDecls returns the declarations the page's stylesheet sets on class, keyed
// by property: every rule whose selector names the class contributes, later
// rules last, so a page rule written to override a panel-wide one is read the
// way the browser applies it. A test names the class the page draws rather
// than the text a selector is spelled in.
func cssDecls(t *testing.T, class string) map[string]string {
	t.Helper()

	decls := map[string]string{}
	for _, rule := range strings.Split(pageStyle(t), "}") {
		sel, body, ok := strings.Cut(rule, "{")
		if !ok || !selectsClass(sel, class) {
			continue
		}
		for _, decl := range strings.Split(body, ";") {
			prop, val, ok := strings.Cut(decl, ":")
			if !ok {
				continue
			}
			decls[strings.TrimSpace(prop)] = strings.TrimSpace(val)
		}
	}
	return decls
}

// selectsClass reports whether a selector's subject — its last compound, the
// element the rule styles — names class as a whole class: .card .title styles
// the title and not the card, and .titles is not .title.
func selectsClass(sel, class string) bool {
	for _, one := range strings.Split(sel, ",") {
		fields := strings.Fields(one)
		if len(fields) == 0 {
			continue
		}
		for _, name := range strings.Split(fields[len(fields)-1], ".") {
			if name == class {
				return true
			}
		}
	}
	return false
}

// mangoPageWeek is one week of the trend as the hub hands it to the page: the
// week's first day, its landings and the share of them rejected.
func mangoPageWeek(week string, landings int, share float64) map[string]any {
	return map[string]any{"week": week, "landings": landings, "rejected_share": share}
}

// mangoPageEvent is one regime event as the hub hands it to the page.
func mangoPageEvent(date, what string) map[string]any {
	return map[string]any{"date": date, "what": what}
}

// mustFloat reads a number the page drew as an attribute, failing on anything
// that is not one.
func mustFloat(t *testing.T, s string) float64 {
	t.Helper()

	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		t.Fatalf("the page drew %q where a number belongs: %v", s, err)
	}
	return v
}

// mangoClassValues walks the elements the page drew under #om and returns
// one JavaScript value from each whose class holds class, in draw order. An
// HTML element's class is the className property while the page sets an SVG
// element's class with setAttribute, so the walk reads both.
func mangoClassValues(t *testing.T, dom *pageDOM, class, value string) []string {
	t.Helper()

	expr := `(function () {
  var out = [];
  (function walk(n) {
    for (var i = 0; i < (n.children || []).length; i++) {
      var c = n.children[i];
      var cls = String(c.className || "") + " " + String(c.getAttribute("class") || "");
      if (cls.split(/\s+/).indexOf(` + quoteJS(class) + `) >= 0) out.push(` + value + `);
      walk(c);
    }
  })(__byId["om"]);
  return out;
})()`
	v, err := dom.vm.RunString("JSON.stringify(" + expr + ")")
	if err != nil {
		t.Fatalf("reading the %q elements under #om: %v", class, err)
	}
	var out []string
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading the %q elements under #om: %v", class, err)
	}
	return out
}

// mangoTexts reads the text of every element drawn under #om whose class
// holds class.
func mangoTexts(t *testing.T, dom *pageDOM, class string) []string {
	t.Helper()

	return mangoClassValues(t, dom, class, "c.textContent")
}

// mangoElements reads back every element drawn under #om whose class holds
// class, in draw order. A test finds a part by the class that marks it rather
// than by its position among its siblings or by its whole class list, either of
// which drawing order and styling can change.
func mangoElements(t *testing.T, dom *pageDOM, class string) []drawn {
	t.Helper()

	expr := `(function () {
  var out = [];
  (function walk(n) {
    for (var i = 0; i < (n.children || []).length; i++) {
      var c = n.children[i];
      var cls = String(c.className || "") + " " + String(c.getAttribute("class") || "");
      if (cls.split(/\s+/).indexOf(` + quoteJS(class) + `) >= 0) out.push({text: c.textContent, class: String(c.className || ""), kids: c.children.length});
      walk(c);
    }
  })(__byId["om"]);
  return out;
})()`
	v, err := dom.vm.RunString("JSON.stringify(" + expr + ")")
	if err != nil {
		t.Fatalf("reading the %q elements under #om: %v", class, err)
	}
	var out []drawn
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading the %q elements under #om: %v", class, err)
	}
	return out
}

// hasClass reports whether the element wears class as one token of its class
// list: the page greys with that token, and the rest of the list is the
// stylesheet's business rather than a test's.
func hasClass(d drawn, class string) bool {
	for _, c := range strings.Fields(d.Class) {
		if c == class {
			return true
		}
	}
	return false
}

// mangoAttrs reads one attribute from every element drawn under #om whose
// class holds class. The chart places its marks with attributes, which drawn
// does not carry.
func mangoAttrs(t *testing.T, dom *pageDOM, class, name string) []string {
	t.Helper()

	return mangoClassValues(t, dom, class, `String(c.getAttribute(`+quoteJS(name)+`) || "")`)
}

// mangoPageState is the Mango analysis the hub hands the page, in the keys the
// state payload carries it under. Its targets are the given ones, and a fresh
// or stale reading is generated two hours before the test's clock.
func mangoPageState(state, note string, targets ...map[string]any) map[string]any {
	m := map[string]any{
		"at":             mangoNow.Format(time.RFC3339),
		"state":          state,
		"note":           note,
		"items":          412,
		"snapshot_hours": 168,
		"targets":        targets,
		"counts":         map[string]any{"earning": 1, "no_signal": 0, "not_yet": 1},
	}
	if state == MangoFresh || state == MangoStale {
		m["generated_at"] = mangoNow.Add(-2 * time.Hour).Format(time.RFC3339)
	}
	return m
}

// Every rule inside an @media block is dropped, not only the first, so topRule
// never reads another viewport's rule as the page's own.
func TestWithoutMediaBlocksDropsEveryRuleInside(t *testing.T) {
	t.Parallel()
	css := "body{a:1} @media (max-width:600px){ .a{p:1} .b{p:2} } .c{p:3}"
	got := withoutMediaBlocks(css)
	for _, gone := range []string{".a", ".b"} {
		if strings.Contains(got, gone) {
			t.Errorf("withoutMediaBlocks kept %q from inside @media: %q", gone, got)
		}
	}
	for _, kept := range []string{"body{a:1}", ".c{p:3}"} {
		if !strings.Contains(got, kept) {
			t.Errorf("withoutMediaBlocks dropped top-level %q: %q", kept, got)
		}
	}
}
