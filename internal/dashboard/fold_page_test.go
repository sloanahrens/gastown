package dashboard

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The page folds every section of its grid (gt-5de3i): one foldable() owns the
// caret, aria-expanded, the keyboard, the saved choice and the one line a
// closed section shows. These tests drive that through the page itself — the
// stub browser builds the markup's sections, so each one is a real element with
// a real heading — rather than reading index.html's source, because a fold that
// is remembered and a fold that only mentions being remembered look the same as
// text.

// foldDefaultOpen is the sections the page starts open for a reader with no
// saved choice. The list is a constant in the page's script and the operator's
// to edit; this test pins what the bead asked for, and the rest of this file
// reads the page's own list rather than assuming it.
var foldDefaultOpen = []string{"news", "landings"}

// newPageDOMOpening is a page whose reader has opened the named sections by
// hand: a saved choice is the page's own way to start a section open, now that
// only News and Landings open by default (gt-bqxpz, gt-jh34cr).
func newPageDOMOpening(t *testing.T, keys ...string) *pageDOM {
	t.Helper()

	saved := map[string]bool{}
	for _, k := range keys {
		saved[k] = false
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatalf("saving the opened sections: %v", err)
	}
	return newPageDOMStoring(t, map[string]string{"gt-fold-2": string(raw)})
}

// foldIsDefaultOpen reports whether key is one of the sections the page opens.
func foldIsDefaultOpen(key string) bool {
	for _, k := range foldDefaultOpen {
		if k == key {
			return true
		}
	}
	return false
}

// foldView is one section's fold as a test reads it back: the class the section
// wears, the header's aria-expanded, role and caret, and the summary line a
// closed section shows in the note's place. NoteHidden is nil for a section
// whose heading carries no note span at all.
type foldView struct {
	Collapsed     bool   `json:"collapsed"`
	Aria          string `json:"aria"`
	Role          string `json:"role"`
	Caret         string `json:"caret"`
	Summary       string `json:"summary"`
	SummaryHidden bool   `json:"summaryHidden"`
	NoteHidden    *bool  `json:"noteHidden"`
	Title         string `json:"title"`
}

// fold reads one section's fold back by its key. A key the page never folded —
// a section whose markup lost its data-fold — fails here rather than reading as
// a zero value.
func (p *pageDOM) fold(t *testing.T, key string) foldView {
	t.Helper()

	v, err := p.vm.RunString("JSON.stringify(__foldRead(" + strconv.Quote(key) + "))")
	if err != nil {
		t.Fatalf("reading the %s section's fold: %v", key, err)
	}
	if v.String() == "null" {
		t.Fatalf("the page folds no section under the key %q", key)
	}
	var f foldView
	if err := json.Unmarshal([]byte(v.String()), &f); err != nil {
		t.Fatalf("reading the %s section's fold: %v", key, err)
	}
	return f
}

// foldKeys is every key the page folded its sections under, in the order the
// markup declares them.
func (p *pageDOM) foldKeys(t *testing.T) []string {
	t.Helper()

	v, err := p.vm.RunString("JSON.stringify(__foldKeys())")
	if err != nil {
		t.Fatalf("reading the page's fold keys: %v", err)
	}
	var keys []string
	if err := json.Unmarshal([]byte(v.String()), &keys); err != nil {
		t.Fatalf("reading the page's fold keys: %v", err)
	}
	return keys
}

// press is one reader input on a section's header: how is "click", "enter" or
// "space", and the page hears the click or the key the browser would deliver.
func (p *pageDOM) press(t *testing.T, key, how string) {
	t.Helper()

	if _, err := p.vm.RunString("__pressFold(" + strconv.Quote(key) + ", " + strconv.Quote(how) + ")"); err != nil {
		t.Fatalf("pressing %s on the %s section: %v", how, key, err)
	}
}

// wantFold checks one section's fold against the state asked for: the class,
// the caret and the aria-expanded the header carries for a closed or open
// section. The three are what a reader sees and what a screen reader hears, and
// they must never disagree.
func wantFold(t *testing.T, got foldView, key string, closed bool) {
	t.Helper()

	if got.Collapsed != closed {
		t.Errorf("the %s section is collapsed=%v, want %v", key, got.Collapsed, closed)
	}
	wantAria, wantCaret := "true", "▾"
	if closed {
		wantAria, wantCaret = "false", "▸"
	}
	if got.Aria != wantAria {
		t.Errorf("the %s section's aria-expanded is %q, want %q", key, got.Aria, wantAria)
	}
	if got.Caret != wantCaret {
		t.Errorf("the %s section's caret reads %q, want %q", key, got.Caret, wantCaret)
	}
	if got.Role != "button" {
		t.Errorf("the %s section's heading has role %q, want button", key, got.Role)
	}
}

// Every section of the grid carries a key of its own, and the page folds each
// one: two sections sharing a key would save one choice over the other, and a
// section with none could not remember anything.
func TestFoldEverySectionHasItsOwnKey(t *testing.T) {
	t.Parallel()

	specs := pageSections(t)
	if len(specs) == 0 {
		t.Fatal("index.html's grid holds no sections")
	}
	seen := map[string]bool{}
	for _, sp := range specs {
		if sp.Key == "" {
			t.Errorf("the section %q carries no data-fold key", sp.Head)
			continue
		}
		if seen[sp.Key] {
			t.Errorf("two sections share the key %q", sp.Key)
		}
		seen[sp.Key] = true
	}
	dom := newPageDOM(t)
	keys := dom.foldKeys(t)
	if len(keys) != len(specs) {
		t.Fatalf("the page folded %d sections, the markup carries %d: %v", len(keys), len(specs), keys)
	}
	for i, sp := range specs {
		if keys[i] != sp.Key {
			t.Errorf("section %d folds under %q, its markup says %q", i, keys[i], sp.Key)
		}
	}
}

// A reader with no saved choice sees the sections the page opens open, and
// every other section closed.
func TestFoldDefaultsFollowThePagesOwnList(t *testing.T) {
	t.Parallel()

	specs := pageSections(t)
	dom := newPageDOM(t)
	for _, sp := range specs {
		wantClosed := !foldIsDefaultOpen(sp.Key) || sp.DefaultCollapsed
		wantFold(t, dom.fold(t, sp.Key), sp.Key, wantClosed)
	}
}

// The header is a button: a click, Enter or Space folds the section, and
// aria-expanded and the caret move with it in both directions.
func TestFoldHeaderTogglesWithClickEnterAndSpace(t *testing.T) {
	t.Parallel()

	for _, how := range []string{"click", "enter", "space"} {
		how := how
		t.Run(how, func(t *testing.T) {
			t.Parallel()

			dom := newPageDOM(t)
			before := dom.fold(t, "cost")
			dom.press(t, "cost", how)
			after := dom.fold(t, "cost")
			wantFold(t, after, "cost", !before.Collapsed)
			dom.press(t, "cost", how)
			wantFold(t, dom.fold(t, "cost"), "cost", before.Collapsed)
		})
	}
}

// clickWithin is a click on one of the heading's own controls — the Attention
// chips — which the browser would deliver with the control as the event's
// target, its click bubbling to the header.
func (p *pageDOM) clickWithin(t *testing.T, key, id string) {
	t.Helper()

	js := `(function () {
		var h = __find(__fold(` + strconv.Quote(key) + `), ":scope > h2");
		__fireOn(h, "click", { type: "click", target: __byId[` + strconv.Quote(id) + `] });
	})()`
	if _, err := p.vm.RunString(js); err != nil {
		t.Fatalf("clicking #%s in the %s heading: %v", id, key, err)
	}
}

// A click that lands on one of the heading's own controls belongs to the
// control: the Attention chips filter the panel, and folding it would hide the
// list they just chose.
func TestFoldLeavesAClickOnItsControlsAlone(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	before := dom.fold(t, "attention")
	dom.clickWithin(t, "attention", "attentionchips")
	wantFold(t, dom.fold(t, "attention"), "attention", before.Collapsed)
}

// A pane that opts out with data-default-collapsed starts closed even where the
// default list would open it: the attribute is the pane's own word against the
// list, and it holds until the reader opens the pane.
func TestFoldPaneThatOptsOutStaysClosed(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	if _, err := dom.vm.RunString(`(function () {
		var sec = __el("section");
		sec.id = "optsout";
		__byId["optsout"] = sec;
		sec.setAttribute("data-default-collapsed", "");
		var h = __el("h2");
		sec.append(h);
		foldable(sec, {key: "optsout", head: h, defaultOpen: true});
	})()`); err != nil {
		t.Fatalf("folding a pane that opts out: %v", err)
	}
	if got := dom.element(t, "optsout"); got.Class != "collapsed" {
		t.Errorf("a pane that opts out of an open default wears %q, want collapsed", got.Class)
	}
}

// A saved choice wins over the default in both directions, and a toggle writes
// the choice where the next load will read it.
func TestFoldSavedChoiceWinsOverTheDefault(t *testing.T) {
	t.Parallel()

	dom := newPageDOMStoring(t, map[string]string{"gt-fold-2": `{"landings":true,"rigs":false}`})
	wantFold(t, dom.fold(t, "landings"), "landings", true) // the default is open
	wantFold(t, dom.fold(t, "rigs"), "rigs", false)        // the default is closed

	dom.press(t, "rigs", "click")
	stored := dom.storage(t)
	var fold map[string]bool
	if err := json.Unmarshal([]byte(stored["gt-fold-2"]), &fold); err != nil {
		t.Fatalf("the page's saved folds: %v (storage: %v)", err, stored)
	}
	if !fold["rigs"] {
		t.Errorf("closing the rigs section saved %v, want rigs:true", fold)
	}
	again := newPageDOMStoring(t, stored)
	wantFold(t, again.fold(t, "rigs"), "rigs", true)
}

// The Cost panel starts closed on every load: a choice saved by an earlier
// session, open or closed, does not restore it. The reader's own toggle still
// works within the page session, and no other panel's default moves
// (gt-7swd8).
func TestFoldCostStartsClosedOnEveryLoad(t *testing.T) {
	t.Parallel()

	for _, saved := range []string{`{}`, `{"cost":false}`, `{"cost":true}`} {
		dom := newPageDOMStoring(t, map[string]string{"gt-fold-2": saved})
		wantFold(t, dom.fold(t, "cost"), "cost", true)
		// the other panels still follow their own lists
		wantFold(t, dom.fold(t, "landings"), "landings", false)
		wantFold(t, dom.fold(t, "rigs"), "rigs", true)
	}

	dom := newPageDOMStoring(t, map[string]string{"gt-fold-2": `{"cost":false}`})
	dom.press(t, "cost", "click")
	wantFold(t, dom.fold(t, "cost"), "cost", false)
	dom.press(t, "cost", "click")
	wantFold(t, dom.fold(t, "cost"), "cost", true)
}

// The fold key was reset once, so a browser still holding the pre-reset entries
// — the old gt-fold map, where true closed a section, and the even older
// gt-collapsed titles — reads every section exactly as a browser with nothing
// saved. A choice made before the reset neither opens a panel the new defaults
// close nor closes Landings, which the new defaults open (gt-3qvtgu).
func TestFoldSavedChoicesFromBeforeTheResetAreIgnored(t *testing.T) {
	t.Parallel()

	before := newPageDOMStoring(t, map[string]string{
		"gt-fold":      `{"landings":true,"polecats":false,"beads":false,"rigs":false,"cost":false}`,
		"gt-collapsed": `{"Landings":true,"Polecats":true,"Rigs":false}`,
	})
	fresh := newPageDOM(t)
	for _, key := range before.foldKeys(t) {
		got, err := json.Marshal(before.fold(t, key))
		if err != nil {
			t.Fatalf("reading the %s section: %v", key, err)
		}
		want, err := json.Marshal(fresh.fold(t, key))
		if err != nil {
			t.Fatalf("reading the fresh page's %s section: %v", key, err)
		}
		if string(got) != string(want) {
			t.Errorf("the %s section reads %s with the pre-reset entries saved, want the fresh page's %s", key, got, want)
		}
	}
}

// Storage that throws — private mode, a locked-down browser — leaves the page
// on its defaults and folding working for the session, and saves nothing it
// cannot save.
func TestFoldSurvivesStorageThatThrows(t *testing.T) {
	t.Parallel()

	dom := newPageDOMNoStorage(t)
	wantFold(t, dom.fold(t, "rigs"), "rigs", true)          // the default is closed
	wantFold(t, dom.fold(t, "landings"), "landings", false) // the default is open

	dom.press(t, "landings", "click")
	wantFold(t, dom.fold(t, "landings"), "landings", true)
	dom.press(t, "rigs", "enter")
	wantFold(t, dom.fold(t, "rigs"), "rigs", false)
}

// The summary line is the closed header's own text: the note's place is taken
// by it while the section is closed and given back when it opens.
func TestFoldSummaryShowsOnlyWhileClosed(t *testing.T) {
	t.Parallel()

	dom := newPageDOMOpening(t, "attention")
	dom.call(t, "renderAttention", map[string]any{
		"attention": map[string]any{"rows": []any{
			map[string]any{"kind": "question", "owner": "operator", "class": "human", "id": "gt-aaaaa", "title": "which one?", "age_sec": 30},
			map[string]any{"kind": "item", "owner": "operator", "class": "pipeline", "rule": "bead-stale", "level": "info", "id": "gt-bbbbb", "age_sec": 30},
		}},
	})

	open := dom.fold(t, "attention")
	if !open.SummaryHidden || open.Summary != "" {
		t.Errorf("an open section shows a summary line %q (hidden=%v)", open.Summary, open.SummaryHidden)
	}
	if open.NoteHidden != nil && *open.NoteHidden {
		t.Error("an open section hides its own note")
	}

	dom.press(t, "attention", "click")
	closed := dom.fold(t, "attention")
	if closed.SummaryHidden || closed.Summary == "" {
		t.Fatalf("a closed section shows no summary line (hidden=%v)", closed.SummaryHidden)
	}
	if closed.NoteHidden != nil && !*closed.NoteHidden {
		t.Error("a closed section still shows the note the summary stands in for")
	}
	if want := "1 need you · 1 in the pipeline"; closed.Summary != want {
		t.Errorf("the closed attention section reads %q, want %q", closed.Summary, want)
	}
}

// A section whose note is only a read age says something a reader can use
// instead: the counts from the same reading the panel draws. The work section
// takes them from the top strip's fields, the attention section from the fields
// the panel counts, and Cost has none of its own yet.
func TestFoldSummaryComesFromTheReading(t *testing.T) {
	t.Parallel()

	// The reader folds the sections first: the summary is what a closed section
	// says when a reading arrives behind it, not something a toggle recomputes.
	// Polecats and Beads start closed, so only Attention, opened here, needs a
	// click.
	dom := newPageDOMOpening(t, "attention")
	dom.press(t, "attention", "click")
	// Cost starts closed on every load (gt-7swd8): no click needed.

	if _, err := dom.vm.RunString(`state = {
		summary_at: "2026-10-29T00:00:00Z",
		summary: {ready_to_land: 1},
		polecats: [
			{rig: "gastown", name: "angharad", state: "working"},
			{rig: "gastown", name: "capable", state: "working"},
			{rig: "gastown", name: "ivy", state: "parked", rig_parked: true},
			{rig: "gastown", name: "merlin", state: "queued"},
			{rig: "gastown", name: "wren", state: "working", rig_parked: true}
		],
		queue: {
			at: "2026-10-29T00:00:00Z",
			ready: [
				{id: "gt-r1", rig: "gastown", title: "a shaped bead", priority: 2, shape: "ok"},
				{id: "gt-r2", rig: "gastown", title: "an unshaped bead", priority: 2, shape: "unshaped"}
			],
			ready_total: 61, landing_total: 5, blocked_total: 29
		},
		attention: {rows: []}
	}; renderAll();`); err != nil {
		t.Fatalf("rendering the page with a reading: %v", err)
	}

	if got, want := dom.fold(t, "polecats").Summary, "2 working"; got != want {
		t.Errorf("the closed polecats section reads %q, want %q", got, want)
	}
	// Every field has its own count, so the line proves which figure feeds
	// which word: one shaped ready bead dispatches of 61 open, and the one
	// unshaped row other than the 59 cut rows is not dispatchable (gt-vlilx4).
	if got, want := dom.fold(t, "beads").Summary, "1+ dispatchable · 61 ready (1 not dispatchable) · 5 landing · 29 blocked"; got != want {
		t.Errorf("the closed beads section reads %q, want %q", got, want)
	}
	// The summary's working count is the top strip's: both leave out the polecat
	// on a parked rig, so the strip and the section agree on the same number.
	if strip := dom.element(t, "strip").Text; !strings.Contains(strip, "2 working") {
		t.Errorf("the top strip reads %q, want its working count to be the summary's 2", strip)
	}
	// Attention's own note is the summary when it has rows; with none it says
	// so rather than leaving the header blank of a figure.
	if got, want := dom.fold(t, "attention").Summary, "nothing needs you"; got != want {
		t.Errorf("the closed attention section with no rows reads %q, want %q", got, want)
	}
	// A closed Cost section's summary is the Cost header's line. This reading has
	// no spend report, so the header names that, last, rather than going quiet.
	if got := dom.fold(t, "cost"); !strings.HasSuffix(got.Summary, "no spend read") || got.SummaryHidden {
		t.Errorf("the closed cost section's summary is %q, want the header naming the missing spend report", got.Summary)
	}
}

// A closed Beads header shows its counts line when the note is only ages, as it
// is when the queue carries the dispatcher's ledger stamp: the tick's age is an
// age part too, not real text that hides the counts (gt-bsrgpt). A warning part
// the note can draw is real text, so the note shows in the header's place.
func TestFoldSummaryBeadsIgnoresTickAge(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		warning bool
		want    []string
		absent  []string
	}{
		{"a note of ages shows the counts", false, []string{"dispatchable", "landing"}, []string{"dispatcher tick"}},
		{"a warning part shows the note", true, []string{"the queue read failed"}, []string{"dispatchable"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			q := workQueueReading(57, 1, 3)
			q["at"] = base.Add(-44 * time.Second).Format(time.RFC3339)
			q["verdicts_at"] = base.Add(-49 * time.Second).Format(time.RFC3339)
			st := workState([]any{}, q)
			read := map[string]any{"at": q["at"], "every_sec": 60}
			if tt.warning {
				read["error"], read["stale"] = true, true
			}
			st["reads"].(map[string]any)["queue"] = read

			dom := newPageDOM(t)
			workClock(t, dom, base)
			renderWorkReading(t, dom, st)

			got := dom.fold(t, "beads").Summary
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("%s: the closed beads header reads %q, want it to contain %q", tt.name, got, want)
				}
			}
			for _, absent := range tt.absent {
				if strings.Contains(got, absent) {
					t.Errorf("%s: the closed beads header reads %q, want no %q", tt.name, got, absent)
				}
			}
		})
	}
}

// A closed section is still drawn into: the render functions write their panes
// whatever the fold says, so opening it shows the last reading with no fetch.
func TestFoldClosedSectionKeepsUpWithTheReading(t *testing.T) {
	t.Parallel()

	read := func(name string) map[string]any {
		return map[string]any{
			"summary_at": "2026-10-29T00:00:00Z",
			"summary":    map[string]any{"ready_to_land": 1},
			"polecats": []any{
				map[string]any{"rig": "gastown", "name": name, "state": "working"},
			},
		}
	}
	dom := newPageDOM(t)
	requests := pageNumber(t, dom, "__fetches.length")
	// Polecats starts closed, so the reading below is drawn behind it.
	callWork(t, dom, read("angharad"))
	first := dom.element(t, "polecats")
	if first.Kids == 0 {
		t.Fatal("a closed section's body was not drawn into")
	}
	callWork(t, dom, read("capable"))
	second := dom.element(t, "polecats")
	if second.Text == first.Text {
		t.Fatalf("a closed section's body stopped following the reading: %q", second.Text)
	}

	dom.press(t, "polecats", "click") // opened
	if dom.fold(t, "polecats").Collapsed {
		t.Error("the polecats section did not open")
	}
	if got := dom.fold(t, "polecats").Summary; got != "" {
		t.Errorf("the opened polecats section still shows the summary %q", got)
	}
	// Closing, drawing and opening the section asked the server for nothing: the
	// last reading is what it shows.
	if got := pageNumber(t, dom, "__fetches.length") - requests; got != 0 {
		t.Errorf("closing, drawing and opening the polecats section sent %d request(s), want none", got)
	}
}

// Setup that runs twice must not fold a section twice: a second caret or a
// second click handler on the same header would make one click fold and open
// it again, so the reader could never close it.
func TestFoldSetupRunTwiceFoldsOnce(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	if _, err := dom.vm.RunString("setupCollapse(); setupCollapse();"); err != nil {
		t.Fatalf("running the page's setup a second time: %v", err)
	}
	carets := pageExpr(t, dom, `(function () {
		var h = __find(__fold("polecats"), ":scope > h2"), n = 0;
		__walk(h, function (c) { if (__cls(c, "caret")) n++; });
		return String(n);
	})()`)
	if carets != "1" {
		t.Fatalf("the polecats header holds %s carets after setup ran twice, want 1", carets)
	}

	// Polecats starts closed, so one press opens it; a second handler would
	// close it again on the same click (gt-jh34cr).
	dom.press(t, "polecats", "click")
	wantFold(t, dom.fold(t, "polecats"), "polecats", false)
}

// With every owner chip switched off the Attention panel says so, and so does
// the closed section's summary: a blank line would read as nothing waiting.
func TestFoldAttentionSummaryWhenEveryOwnerChipIsOff(t *testing.T) {
	t.Parallel()

	dom := newPageDOMStoring(t, map[string]string{"gt-attention-owners": "[]"})
	if _, err := dom.vm.RunString(`state = {
		summary_at: "2026-10-29T00:00:00Z",
		attention: {rows: [{owner: "operator", kind: "question", class: "needs"}]}
	}; renderAll();`); err != nil {
		t.Fatalf("rendering a reading with every owner chip off: %v", err)
	}

	if got, want := dom.fold(t, "attention").Summary, "every owner chip is off"; got != want {
		t.Errorf("the closed attention section reads %q, want %q", got, want)
	}
}

// Polecats and Beads both start closed for a reader with no saved choice, and a
// choice the reader saved still wins over either (gt-lpo20, gt-jh34cr).
func TestPolecatsAndBeadsStartClosedByDefault(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	wantFold(t, dom.fold(t, "polecats"), "polecats", true)
	wantFold(t, dom.fold(t, "beads"), "beads", true)

	beadsOpen := newPageDOMStoring(t, map[string]string{"gt-fold-2": `{"beads":false}`})
	wantFold(t, beadsOpen.fold(t, "beads"), "beads", false)
	polecatsOpen := newPageDOMStoring(t, map[string]string{"gt-fold-2": `{"polecats":false}`})
	wantFold(t, polecatsOpen.fold(t, "polecats"), "polecats", false)
	polecatsClosed := newPageDOMStoring(t, map[string]string{"gt-fold-2": `{"polecats":true}`})
	wantFold(t, polecatsClosed.fold(t, "polecats"), "polecats", true)
}

// The Polecats and Beads headers carry their summary while open as well as
// closed: Polecats the seats the table folds, Beads the queue's four figures.
// The counts come from the same reading the panels draw, so the header and the
// panel cannot disagree, and a queue nobody has read is no line at all
// (gt-lpo20).
func TestPolecatsAndBeadsHeadersCarryASummary(t *testing.T) {
	t.Parallel()

	lookStates := []string{"needs-human", "needs-overseer", "needs-operator", "stalled", "recovery"}
	pcs := []any{seat("gastown", "working", "working", "gt-one", "a bead", "", 0)}
	for i, state := range lookStates {
		pcs = append(pcs, seat("gastown", "look"+strconv.Itoa(i), state, "", "", "", 0))
	}
	for i := 0; i < 17; i++ {
		pcs = append(pcs, seat("gastown", "idle"+strconv.Itoa(i), "idle", "", "", "", 0))
	}
	ready := []any{}
	for i := 0; i < 4; i++ {
		ready = append(ready, map[string]any{"id": "gt-ready" + strconv.Itoa(i), "rig": "gastown", "title": "a ready bead", "priority": 2, "shape": "ok"})
	}
	q := map[string]any{
		"at": time.Now().UTC().Format(time.RFC3339), "ready_total": 61, "landing_total": 0,
		"blocked_total": 29,
		"ready":         ready, "landing": []any{}, "blocked": []any{},
	}

	dom := newPageDOM(t)
	// Polecats starts closed, so the reader opens it to read the table with its
	// summary beside its note (gt-jh34cr).
	dom.press(t, "polecats", "click")
	renderWorkReading(t, dom, workState(pcs, q))

	// The opened Polecats header shows its summary and its note together.
	if got, want := dom.fold(t, "polecats").Summary, "1 working · 5 need a look · 17 idle"; got != want {
		t.Errorf("the open polecats header reads %q, want %q", got, want)
	}
	if f := dom.fold(t, "polecats"); f.SummaryHidden || (f.NoteHidden != nil && *f.NoteHidden) {
		t.Errorf("the open polecats header hides its summary (hidden=%v) or its note (hidden=%v)", f.SummaryHidden, f.NoteHidden)
	}
	// The table it summarises counts the same seats.
	table := dom.element(t, "polecats").Text
	for _, want := range []string{"needs a look (5)", "17 idle ("} {
		if !strings.Contains(table, want) {
			t.Errorf("the polecats table does not carry %q: %.200q", want, table)
		}
	}

	// Beads starts closed: four figures in the note's place.
	if got, want := dom.fold(t, "beads").Summary, "4+ dispatchable · 61 ready · 0 landing · 29 blocked"; got != want {
		t.Errorf("the closed beads header reads %q, want %q", got, want)
	}
	if f := dom.fold(t, "beads"); f.SummaryHidden || f.NoteHidden == nil || !*f.NoteHidden {
		t.Errorf("the closed beads header shows no summary (hidden=%v) or still shows the note (hidden=%v)", f.SummaryHidden, f.NoteHidden)
	}

	// Opening Beads keeps its figures and gives the note back beside them.
	dom.press(t, "beads", "click")
	if got, want := dom.fold(t, "beads").Summary, "4+ dispatchable · 61 ready · 0 landing · 29 blocked"; got != want {
		t.Errorf("the opened beads header reads %q, want %q", got, want)
	}
	if f := dom.fold(t, "beads"); f.SummaryHidden || (f.NoteHidden != nil && *f.NoteHidden) {
		t.Errorf("the opened beads header hides its summary (hidden=%v) or its note (hidden=%v)", f.SummaryHidden, f.NoteHidden)
	}
	queue := dom.element(t, "beads").Text
	for _, want := range []string{"4", "start now", "61", "ready", "29 beads blocked"} {
		if !strings.Contains(queue, want) {
			t.Errorf("the beads panel does not carry %q: %.200q", want, queue)
		}
	}

	// Closing Polecats moves its summary into the note's place, unchanged.
	dom.press(t, "polecats", "click")
	if got, want := dom.fold(t, "polecats").Summary, "1 working · 5 need a look · 17 idle"; got != want {
		t.Errorf("the closed polecats header reads %q, want %q", got, want)
	}

	// No queue read yet is no Beads line, not four zeros.
	unread := newPageDOM(t)
	renderWorkReading(t, unread, workState(pcs, nil))
	if f := unread.fold(t, "beads"); f.Summary != "" || !f.SummaryHidden {
		t.Errorf("beads with no queue read shows the summary %q (hidden=%v), want none", f.Summary, f.SummaryHidden)
	}
}

// The Beads fold header names how much of the ready total no dispatcher will take (gt-vlilx4).
func TestBeadsHeaderNamesReadyBeadsNotDispatchable(t *testing.T) {
	t.Parallel()
	claimed := func(id string) map[string]any {
		row := readyRow(id, "held")
		row["assignee"] = "gastown/polecats/dag"
		return row
	}
	rows := []map[string]any{readyRow("gt-now", "ok")}
	for i := 0; i < 60; i++ {
		rows = append(rows, claimed("gt-claimed"+strconv.Itoa(i)))
	}
	for i := 0; i < 13; i++ {
		rows = append(rows, townRow("hq-town"+strconv.Itoa(i), "ok"))
	}
	mixed := queueRead(rows...)
	mixed["ready_total"] = 74
	var takeable []map[string]any
	for i := 0; i < 5; i++ {
		takeable = append(takeable, readyRow("gt-take"+strconv.Itoa(i), "ok"))
	}
	for _, tt := range []struct {
		name  string
		queue map[string]any
		want  string
		plain bool
	}{
		{"claimed and town-store beads are not dispatchable", mixed, "74 ready (73 not dispatchable)", false},
		{"every ready bead is dispatchable", queueRead(takeable...), "5 ready", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dom := newPageDOM(t)
			renderWorkReading(t, dom, workState([]any{}, tt.queue))
			got := dom.fold(t, "beads").Summary
			if !strings.Contains(got, tt.want) {
				t.Errorf("the beads summary reads %q, want it to contain %q", got, tt.want)
			}
			if tt.plain && strings.Contains(got, "(") {
				t.Errorf("the beads summary reads %q, want no not-dispatchable count", got)
			}
		})
	}
}

// renderWorkReading hands the page a reading and redraws every panel, so the
// folds' summaries are repainted the way a push repaints them.
func renderWorkReading(t *testing.T, dom *pageDOM, st map[string]any) {
	t.Helper()

	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("encoding the reading: %v", err)
	}
	if _, err := dom.vm.RunString("state = " + string(raw) + "; renderAll();"); err != nil {
		t.Fatalf("rendering the reading: %v", err)
	}
}

// The reader's own choice for the one panel that opens by default, and for one
// that starts closed, is remembered the way the page remembers every fold: the
// next load finds each as it was left (gt-bqxpz).
func TestFoldStateIsRemembered(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	dom.press(t, "landings", "click") // closes the default-open panel
	dom.press(t, "rigs", "click")     // opens a default-closed one
	stored := dom.storage(t)
	var saved map[string]bool
	if err := json.Unmarshal([]byte(stored["gt-fold-2"]), &saved); err != nil {
		t.Fatalf("the page's saved folds: %v (storage: %v)", err, stored)
	}
	if !saved["landings"] || saved["rigs"] {
		t.Errorf("the page saved %v, want landings:true and rigs:false", saved)
	}
	again := newPageDOMStoring(t, stored)
	wantFold(t, again.fold(t, "landings"), "landings", true)
	wantFold(t, again.fold(t, "rigs"), "rigs", false)
}
