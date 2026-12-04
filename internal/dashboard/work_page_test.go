package dashboard

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The Polecats and Beads panels are drawn by workSeats and workQueue, so a test
// feeds the page the reading the server would send and reads back what the
// panels drew: the seat rows, the queue summary, the blocked line and the folded
// list. Work replaced the Polecats and Work queue panels (gt-vcr3z), which drew
// the same beads twice, and Polecats and Beads replaced Work (gt-sfpm6).

// workState is one page state for the panel: the seats and the queue reading,
// with both read statuses fresh.
func workState(polecats []any, queue map[string]any) map[string]any {
	now := time.Now().UTC().Format(time.RFC3339)
	s := map[string]any{
		"summary":    map[string]any{"seats_cap": 4},
		"summary_at": now,
		"polecats":   polecats,
		"reads": map[string]any{
			"seats": map[string]any{"at": now, "every_sec": 60},
			"queue": map[string]any{"at": now, "every_sec": 60},
		},
	}
	if queue != nil {
		s["queue"] = queue
	}
	return s
}

// workRows reads every seat row the panel drew, folded or not, as the text of
// its cells. Every cell is a span — the hints a row carries are buttons in a
// div of their own — so a row reads as its six columns however much it
// carries.
func workRows(t *testing.T, dom *pageDOM) [][]string {
	t.Helper()

	v, err := dom.vm.RunString(`JSON.stringify((() => {
		const out = [];
		(function walk(n) {
			for (const c of (n.children || [])) {
				if (String(c.className).split(" ").indexOf("workrow") >= 0) {
					out.push(c.children.__arr.filter(x => x.tagName === "SPAN").map(x => x.textContent));
				}
				walk(c);
			}
		})(__byId["polecats"]);
		return out;
	})())`)
	if err != nil {
		t.Fatalf("reading the panel's seat rows: %v", err)
	}
	var out [][]string
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading the panel's seat rows: %v", err)
	}
	return out
}

// workChild reads the first child of the Polecats or the Beads panel wearing
// class, as the text it reads and the classes beneath it.
func workChild(t *testing.T, dom *pageDOM, class string) drawn {
	t.Helper()

	js := `JSON.stringify((() => {
		const x = __byId["polecats"].children.__arr.concat(__byId["beads"].children.__arr).find(c => String(c.className).split(" ").indexOf(` + quoteJS(class) + `) >= 0);
		return x ? {text: x.textContent, class: x.className, title: x.title, hidden: !!x.hidden, kids: x.children.length} : null;
	})())`
	v, err := dom.vm.RunString(js)
	if err != nil {
		t.Fatalf("reading the work panels' %s: %v", class, err)
	}
	if v.String() == "null" {
		t.Fatalf("the panel drew no %s", class)
	}
	var d drawn
	if err := json.Unmarshal([]byte(v.String()), &d); err != nil {
		t.Fatalf("reading the work panels' %s: %v", class, err)
	}
	return d
}

// quoteJS is a JavaScript string literal for s.
func quoteJS(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// seat is a polecat reading for the panel's tests.
func seat(rig, name, state, bead, title, agent string, slungAgo time.Duration) map[string]any {
	p := map[string]any{"rig": rig, "name": name, "state": state, "has_session": true}
	if bead != "" {
		p["bead"], p["title"], p["priority"] = bead, title, 3
	}
	if agent != "" {
		p["agent"] = agent
	}
	if slungAgo > 0 {
		at := time.Now().UTC().Add(-slungAgo).Format(time.RFC3339)
		p["slung"], p["last_active"] = at, at
	}
	return p
}

// workQueueReading is a queue reading: the three totals and one dispatchable
// ready bead.
func workQueueReading(ready, landing, blocked int) map[string]any {
	blockedRows := []any{}
	for i := 0; i < blocked; i++ {
		blockedRows = append(blockedRows, map[string]any{"id": "gt-blocked" + string(rune('a'+i)), "title": "waits on another bead", "priority": 2})
	}
	return map[string]any{
		"at": time.Now().UTC().Format(time.RFC3339), "ready_total": ready, "landing_total": landing,
		"blocked_total": blocked,
		"ready":         []any{map[string]any{"id": "gt-a", "rig": "gastown", "title": "a bead", "priority": 2, "shape": "ok"}},
		"landing":       []any{},
		"blocked":       blockedRows,
	}
}

// TestTheWorkPanelDrawsARowPerSeat drives the panel over two seats — one
// holding a bead, one idle — and reads the rows back: the polecat, the agent
// the session runs, the bead with its title, the state and the bead's age,
// in that order, with the seats holding nothing folded under the ones that
// hold something (gt-vcr3z).
func TestTheWorkPanelDrawsARowPerSeat(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{
		seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel replaces Polecats and Work queue", "deepseek-flash", 12*time.Minute),
		seat("gastown", "furiosa", "idle", "", "", "deepseek-flash", 0),
	}, workQueueReading(57, 1, 121)))

	rows := workRows(t, dom)
	if len(rows) != 3 {
		t.Fatalf("the panel drew %d rows (%v), want a header and two seats", len(rows), rows)
	}
	if got := rows[0]; strings.Join(got, " ") != "Polecat Model Bead State Age Points" {
		t.Errorf("the header row reads %v", got)
	}
	busy := rows[1]
	if len(busy) != 6 {
		t.Fatalf("a seat's row has %d cells (%v), want six", len(busy), busy)
	}
	if busy[0] != "dementus" {
		t.Errorf("the row does not lead with the polecat: %v", busy)
	}
	if busy[1] != "flash" {
		t.Errorf("the row does not name the agent its session runs: %v", busy)
	}
	if !strings.Contains(busy[2], "gt-vcr3z") || !strings.Contains(busy[2], "one Work panel replaces") {
		t.Errorf("the row does not carry the bead and its title: %v", busy)
	}
	if busy[3] != "working" {
		t.Errorf("the row does not carry the seat's state: %v", busy)
	}
	if busy[4] != "12m" {
		t.Errorf("the row does not age the bead on the seat: %v", busy)
	}
	// The idle seat is drawn in the same row shape, folded under the seats that
	// hold something rather than left out. It holds no bead, so it names no
	// agent and names its rig in the Bead column instead (gt-hnztc).
	idle := rows[2]
	if len(idle) != 6 || idle[0] != "furiosa" || idle[1] != "" || idle[2] != "gastown" || idle[3] != "idle" || idle[4] != "" || idle[5] != "" {
		t.Errorf("the idle seat's row reads %v", idle)
	}
	if !strings.Contains(workText(t, dom), "1 idle (free to take work; the model is chosen when work is dispatched)") {
		t.Error("the idle seat is not folded under a summary that says what it is")
	}
}

// workSeatRow is one seat row the panel drew, reading its polecat and state
// cells, whether a collapsed fold hides it, and the commands it carries.
type workSeatRow struct {
	Name   string   `json:"name"`
	State  string   `json:"state"`
	Head   bool     `json:"head"`
	Hidden bool     `json:"hidden"`
	Cmds   []string `json:"cmds"`
}

// workSeatRowsDrawn reads every seat row in the panel, folded or not, carrying
// down the hidden attribute the page sets on the wrapper of the fold a row
// sits in: the page hides the fold, not each row inside it.
func workSeatRowsDrawn(t *testing.T, dom *pageDOM) []workSeatRow {
	t.Helper()

	v, err := dom.vm.RunString(`JSON.stringify((() => {
		const out = [];
		(function walk(n, hidden) {
			for (const c of (n.children || [])) {
				const cls = String(c.className).split(" ");
				const h = hidden || !!c.hidden;
				if (cls.indexOf("workrow") >= 0) {
					const spans = c.children.__arr.filter(x => x.tagName === "SPAN").map(x => x.textContent);
					const cmds = [];
					c.children.__arr.filter(x => String(x.className).split(" ").indexOf("whints") >= 0)
						.forEach(x => x.children.__arr.forEach(b => cmds.push(b.textContent)));
					out.push({name: spans[0] || "", state: spans[3] || "", head: cls.indexOf("whead") >= 0, hidden: h, cmds: cmds});
				}
				walk(c, h);
			}
		})(__byId["polecats"], false);
		return out;
	})())`)
	if err != nil {
		t.Fatalf("reading the panel's seat rows: %v", err)
	}
	var out []workSeatRow
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading the panel's seat rows: %v", err)
	}
	return out
}

// workSeatOfEveryState is one seat in every state the inventory can read, in an
// order the panel must not keep.
func workSeatOfEveryState() []any {
	recovery := seat("gastown", "recov", "recovery", "", "", "", 0)
	recovery["hints"] = []any{"gt polecat recover gastown/recov"}
	return []any{
		seat("gastown", "stall", "stalled", "gt-stall", "nothing is doing it", "deepseek-flash", time.Minute),
		seat("gastown", "work", "working", "gt-work", "on the job", "deepseek-flash", time.Minute),
		recovery,
		seat("gastown", "queue", "queued", "gt-queue", "submitted", "deepseek-flash", time.Minute),
		seat("gastown", "human", "needs-human", "gt-human", "waiting on a person", "deepseek-flash", time.Minute),
		seat("gastown", "spawn", "spawning", "gt-spawn", "up in a moment", "deepseek-flash", time.Minute),
		seat("gastown", "gate", "gating", "gt-gate", "being gated", "deepseek-flash", time.Minute),
		seat("gastown", "unread", "unknown", "", "", "", 0),
		seat("gastown", "quiet", "quiet", "gt-quiet", "silent ten minutes", "deepseek-flash", time.Minute),
		seat("gastown", "review", "review-needed", "", "", "", 0),
	}
}

// statesOf reads the state cells of the rows hidden or shown, in the order the
// panel drew them.
func statesOf(rows []workSeatRow, hidden bool) []string {
	var out []string
	for _, r := range rows {
		if !r.Head && r.Hidden == hidden {
			out = append(out, r.State)
		}
	}
	return out
}

// TestTheWorkPanelLeadsWithTheLiveSeatsAndFoldsTheOnesThatNeedALook drives the
// panel over a seat in every state and reads the table back: the seats the
// town is using draw first, ordered working, spawning, queued, gating, quiet;
// the states that want an operator sit together in one collapsed "needs a
// look (N)" fold below them, holding their commands until it is opened
// (gt-n7yb8).
func TestTheWorkPanelLeadsWithTheLiveSeatsAndFoldsTheOnesThatNeedALook(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	callWork(t, dom, workState(workSeatOfEveryState(), workQueueReading(1, 0, 0)))

	rows := workSeatRowsDrawn(t, dom)
	if len(rows) != 11 || !rows[0].Head {
		t.Fatalf("the panel drew %d rows with head=%v, want a header and ten seats", len(rows), len(rows) > 0 && rows[0].Head)
	}
	if got, want := strings.Join(statesOf(rows[1:], false), " "), "working spawning queued gating quiet"; got != want {
		t.Errorf("the live seats read %q, want %q", got, want)
	}
	if got, want := strings.Join(statesOf(rows[1:], true), " "), "needs-human stalled unknown recovery review-needed"; got != want {
		t.Errorf("the folded seats read %q, want %q", got, want)
	}
	if !strings.Contains(workText(t, dom), "needs a look (5)") {
		t.Errorf("the folded seats are not under one needs-a-look summary: %q", workText(t, dom))
	}
	// A folded seat keeps its commands: they are drawn, and the collapse is
	// what keeps them out of sight until the operator opens it.
	var recov *workSeatRow
	for i := range rows {
		if rows[i].Name == "recov" {
			recov = &rows[i]
		}
	}
	if recov == nil || !recov.Hidden || len(recov.Cmds) != 1 || recov.Cmds[0] != "gt polecat recover gastown/recov" {
		t.Fatalf("the recovery seat draws %+v, want it hidden with its command", recov)
	}

	// Opening the fold shows the seats and their commands, in the same rows.
	if _, err := dom.vm.RunString(`(() => {
		const t = __byId["polecats"].children.__arr.find(c => String(c.className).split(" ").indexOf("wtable") >= 0);
		const d = t.children.__arr.find(c => c.tagName === "DETAILS" && c.textContent.indexOf("needs a look") === 0);
		__clickSummary(d);
	})()`); err != nil {
		t.Fatal(err)
	}
	opened := workSeatRowsDrawn(t, dom)
	if got := statesOf(opened[1:], true); len(got) != 0 {
		t.Errorf("after opening the fold %q are still hidden", got)
	}
	for _, r := range opened {
		if r.Name == "recov" && (len(r.Cmds) != 1 || r.Cmds[0] != "gt polecat recover gastown/recov") {
			t.Errorf("the opened recovery row carries %v, want its command", r.Cmds)
		}
	}
}

// TestTheWorkPanelKeepsTheNeedsALookFoldAcrossPolls opens the fold over the
// seats that want an operator and redraws the panel with a changed reading,
// then closes it and redraws again. The fold follows the operator, not the
// poll: its open state lives outside the rows each render rebuilds, so a redraw
// must read it back rather than draw the fold closed again (gt-n7yb8).
func TestTheWorkPanelKeepsTheNeedsALookFoldAcrossPolls(t *testing.T) {
	t.Parallel()

	working := func() any {
		return seat("gastown", "dementus", "working", "gt-n7yb8", "one table", "deepseek-flash", time.Minute)
	}
	first := workState([]any{
		working(),
		seat("gastown", "stall", "stalled", "gt-stall", "nothing is doing it", "deepseek-flash", time.Minute),
	}, workQueueReading(1, 0, 0))
	// A changed seat list, so the next poll rebuilds the table rather than
	// returning early on an unchanged key.
	next := workState([]any{
		working(),
		seat("gastown", "stall", "stalled", "gt-stall", "nothing is doing it", "deepseek-flash", time.Minute),
		seat("gastown", "human", "needs-human", "gt-human", "waiting on a person", "deepseek-flash", time.Minute),
	}, workQueueReading(2, 0, 0))

	type foldState struct {
		Open   bool `json:"open"`
		Hidden bool `json:"hidden"`
		Rows   int  `json:"rows"`
	}
	read := func(dom *pageDOM) foldState {
		t.Helper()
		v, err := dom.vm.RunString(`JSON.stringify((() => {
			const t = __byId["polecats"].children.__arr.find(c => String(c.className).split(" ").indexOf("wtable") >= 0);
			if (!t) return null;
			const d = t.children.__arr.find(c => c.tagName === "DETAILS" && c.textContent.indexOf("needs a look") === 0);
			const w = t.children.__arr.find(c => String(c.className).split(" ").indexOf("wfoldrows") >= 0);
			return d && w ? {open: !!d.open, hidden: !!w.hidden, rows: w.children.length} : null;
		})())`)
		if err != nil {
			t.Fatalf("reading the needs-a-look fold: %v", err)
		}
		if v.String() == "null" {
			t.Fatal("the panel drew no needs-a-look fold")
		}
		var f foldState
		if err := json.Unmarshal([]byte(v.String()), &f); err != nil {
			t.Fatalf("reading the needs-a-look fold: %v", err)
		}
		return f
	}
	click := func(dom *pageDOM) {
		t.Helper()
		if _, err := dom.vm.RunString(`(() => {
			const t = __byId["polecats"].children.__arr.find(c => String(c.className).split(" ").indexOf("wtable") >= 0);
			__clickSummary(t.children.__arr.find(c => c.tagName === "DETAILS" && c.textContent.indexOf("needs a look") === 0));
		})()`); err != nil {
			t.Fatal(err)
		}
	}

	dom := newPageDOM(t)
	callWork(t, dom, first)
	if got := read(dom); got.Open || !got.Hidden || got.Rows != 1 {
		t.Fatalf("the fold reads open=%v hidden=%v over %d rows before an operator touches it, want it closed over its one seat", got.Open, got.Hidden, got.Rows)
	}

	click(dom)
	if got := read(dom); !got.Open || got.Hidden {
		t.Fatalf("a click on the summary left the fold open=%v hidden=%v, want it open", got.Open, got.Hidden)
	}

	callWork(t, dom, next)
	if text := workText(t, dom); !strings.Contains(text, "needs a look (2)") {
		t.Fatalf("the second poll did not redraw the fold, so the test says nothing about the next poll: %q", text)
	}
	if got := read(dom); !got.Open || got.Hidden || got.Rows != 2 {
		t.Errorf("after a redraw the fold reads open=%v hidden=%v over %d rows, want it open over both seats", got.Open, got.Hidden, got.Rows)
	}

	click(dom)
	if got := read(dom); got.Open || !got.Hidden {
		t.Fatalf("a click on the open fold left it open=%v hidden=%v, want it closed", got.Open, got.Hidden)
	}
	callWork(t, dom, first)
	if got := read(dom); got.Open || !got.Hidden {
		t.Errorf("the fold reads open=%v hidden=%v after the operator closed it and a poll redrew the table, want it closed", got.Open, got.Hidden)
	}
}

// TestTheWorkHeaderAndItsRowsShareOneColumnTemplate checks the table's layout
// where a test without a browser can check it: the table is one grid container,
// and the header, the live rows and a fold's rows are its own items — directly,
// or through a fold wrapper that is itself a direct child — so the tracks each
// row takes really are the table's. Each row draws one cell per track the table
// declares, and the count is read from the rule rather than repeated here, so a
// row or a track that gains a column without the other breaks the one template
// the header and the cells share. A row nested anywhere else would resolve its
// subgrid against a parent with no tracks, which the declaration strings alone
// would not catch (gt-n7yb8).
func TestTheWorkHeaderAndItsRowsShareOneColumnTemplate(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{
		seat("gastown", "dementus", "working", "gt-n7yb8", "one table", "deepseek-flash", time.Minute),
		seat("gastown", "stall", "stalled", "gt-stall", "nothing is doing it", "deepseek-flash", time.Minute),
	}, workQueueReading(1, 0, 0)))
	v, err := dom.vm.RunString(`JSON.stringify((() => {
		const t = __byId["polecats"].children.__arr.find(c => String(c.className).split(" ").indexOf("wtable") >= 0);
		if (!t) return null;
		const cls = n => String(n.className).split(" ");
		const kind = c => c.tagName === "DETAILS" ? "fold"
			: cls(c).indexOf("wfoldrows") >= 0 ? "wfoldrows"
			: cls(c).indexOf("whead") >= 0 ? "whead"
			: cls(c).indexOf("workrow") >= 0 ? "row" : cls(c).join(" ");
		const rows = [];
		(function walk(n, where) {
			for (const c of (n.children || [])) {
				const here = cls(c).indexOf("wfoldrows") >= 0 ? "wfoldrows" : where;
				if (cls(c).indexOf("workrow") >= 0) {
					rows.push({where: where, head: cls(c).indexOf("whead") >= 0, cells: c.children.__arr.filter(x => x.tagName === "SPAN").length});
				}
				walk(c, here);
			}
		})(t, "table");
		return {
			direct: t.children.__arr.map(kind),
			rows: rows,
			foldRows: t.children.__arr.filter(c => cls(c).indexOf("wfoldrows") >= 0)
				.map(c => c.children.__arr.filter(x => cls(x).indexOf("workrow") >= 0).length)
		};
	})())`)
	if err != nil {
		t.Fatalf("reading the seat table: %v", err)
	}
	if v.String() == "null" {
		t.Fatal("the panel drew no seat table")
	}
	var table struct {
		Direct []string `json:"direct"`
		Rows   []struct {
			Where string `json:"where"`
			Head  bool   `json:"head"`
			Cells int    `json:"cells"`
		} `json:"rows"`
		FoldRows []int `json:"foldRows"`
	}
	if err := json.Unmarshal([]byte(v.String()), &table); err != nil {
		t.Fatalf("reading the seat table: %v", err)
	}
	// The table's own children: the header, the live seat, and the fold's
	// summary with its wrapper beside it. The stalled seat rides the wrapper.
	if got, want := strings.Join(table.Direct, " "), "whead row fold wfoldrows"; got != want {
		t.Errorf("the seat table's own children read %q, want %q", got, want)
	}
	if len(table.Rows) != 3 {
		t.Fatalf("the table draws %d rows, want the header, the live seat and the folded one: %+v", len(table.Rows), table.Rows)
	}
	for _, r := range table.Rows {
		if r.Where != "table" && r.Where != "wfoldrows" {
			t.Errorf("a seat row sits in %q, not in the table or a fold's wrapper, so its subgrid resolves against no tracks", r.Where)
		}
	}
	if !table.Rows[0].Head || table.Rows[1].Head || table.Rows[2].Head {
		t.Errorf("the table's rows read as heads %v %v %v, want only the first", table.Rows[0].Head, table.Rows[1].Head, table.Rows[2].Head)
	}
	if len(table.FoldRows) != 1 || table.FoldRows[0] != 1 {
		t.Errorf("the fold's wrapper holds %v rows, want the one folded seat", table.FoldRows)
	}

	tracks := 0
	for _, decl := range strings.Split(cssRule(t, ".wtable"), ";") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(decl), "grid-template-columns:"); ok {
			tracks = 0
			for _, tok := range strings.Fields(v) {
				if !strings.HasPrefix(tok, "[") {
					tracks++
				}
			}
		}
	}
	if tracks == 0 {
		t.Fatal("the Work panel's seat table lays out no columns")
	}
	for _, r := range table.Rows {
		if r.Cells != tracks {
			t.Errorf("a seat row draws %d cells, want the template's %d tracks", r.Cells, tracks)
		}
	}

	// How a row takes the table's tracks: it is a grid item spanning the table
	// and declares subgrid. The unit tier has no browser to measure a column's
	// position, so these declarations plus where the rows sit above are the
	// claim; the template's own value is not copied into this test.
	for _, sel := range []string{".workrow", ".wfoldrows"} {
		rule := cssRule(t, sel)
		if !strings.Contains(rule, "grid-template-columns:subgrid") {
			t.Errorf("%s lays out its own columns instead of the table's: %s", sel, rule)
		}
		if !strings.Contains(rule, "grid-column:1 / -1") {
			t.Errorf("%s does not span the table's columns: %s", sel, rule)
		}
	}
}

// TestTheWorkPanelGivesASeatHoldingNoBeadItsRig drives the panel over the
// seats an idle pool holds — one whose agent bead still records the model of
// the last job it ran, one with nothing recorded, and a seat in a parked rig
// holding nothing — beside two seats that do hold a bead, one of them in a
// parked rig. A seat holding nothing draws an empty Agent cell and names its
// rig where the bead would go, so the row says where the seat is rather than
// which model its last job ran; a seat holding a bead reads as it always did
// (gt-hnztc).
func TestTheWorkPanelGivesASeatHoldingNoBeadItsRig(t *testing.T) {
	t.Parallel()

	recorded := seat("devops", "capstan", "idle", "", "", "deepseek-flash", 0)
	blank := seat("devops", "halyard", "idle", "", "", "", 0)
	parkedIdle := seat("devops", "anchor", "idle", "", "", "claude-sonnet", 0)
	parkedIdle["rig_parked"] = true
	parkedBusy := seat("devops", "windlass", "working", "dv-parked", "work in a parked rig", "claude-sonnet", time.Minute)
	parkedBusy["rig_parked"] = true
	working := seat("gastown", "dementus", "working", "gt-hnztc", "an idle seat names its rig", "deepseek-flash", time.Minute)

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{working, recorded, blank, parkedIdle, parkedBusy}, workQueueReading(1, 0, 0)))

	// The rows come back in the panel's own order: the seats holding a bead,
	// the parked fold (the working seat of it first), then the idle seats.
	agents := workCells(t, dom, "wagent")
	if len(agents) != 5 {
		t.Fatalf("the panel drew %d agent cells, want 5", len(agents))
	}
	if agents[0].Text != "flash" || agents[1].Text != "sonnet" {
		t.Errorf("a seat holding a bead no longer names the agent its session runs: %q, %q", agents[0].Text, agents[1].Text)
	}
	for i, who := range []string{"the parked rig's seat", "the idle seat with a recorded agent", "the idle seat with none"} {
		if got := agents[i+2]; got.Text != "" {
			t.Errorf("%s names a model: %q", who, got.Text)
		}
	}
	if want := "the model is chosen when work is dispatched"; !strings.Contains(agents[2].Title, want) {
		t.Errorf("an idle row does not say its model comes with the work: %q", agents[2].Title)
	}

	// The rig stands in the Bead column, where the bead would have been.
	beads := workCells(t, dom, "wbead")
	if len(beads) != 5 {
		t.Fatalf("the panel drew %d bead cells, want 5", len(beads))
	}
	if !strings.Contains(beads[1].Text, "dv-parked") || !strings.Contains(beads[1].Text, "work in a parked rig") {
		t.Errorf("a parked rig's seat holding a bead no longer carries it: %q", beads[1].Text)
	}
	for i := 2; i < 5; i++ {
		if beads[i].Text != "devops" {
			t.Errorf("a seat holding no bead does not name its rig: %q", beads[i].Text)
		}
	}
	if !strings.Contains(beads[3].Title, "devops") {
		t.Errorf("the rig the seat names does not carry its rig on hover: %q", beads[3].Title)
	}

	if text := workText(t, dom); !strings.Contains(text, "2 idle (free to take work; the model is chosen when work is dispatched)") {
		t.Errorf("the idle fold does not say when a seat's model is chosen: %q", text)
	}
}

// TestTheWorkPanelNamesAModelOnlyForABeadASeatHolds drives the panel over the
// rows the Agent cell is read from where the state and the bead disagree: a
// seat read as idle that does hold a bead names the model that bead was
// dispatched with, a seat holding nothing whose state carries a reason keeps
// that reason in the Bead column, and a parked rig's seat holding nothing
// names its rig with the inventory's reason beside it on hover. The reason a
// seat was read into is named wherever the row draws without a rig (gt-70txs).
func TestTheWorkPanelNamesAModelOnlyForABeadASeatHolds(t *testing.T) {
	t.Parallel()

	// A hook can outlive the read of the seat's state, so the two disagree.
	held := seat("gastown", "dementus", "idle", "gt-70txs", "the row names the bead's model", "deepseek-flash", time.Minute)
	// A seat holding nothing with no rig in its reading: the reason stands
	// where the rig would.
	reasoned := seat("", "flotsam", "recovery", "", "", "", 0)
	reasoned["reason"] = "its worktree needs recovery before reuse"
	parkedIdle := seat("devops", "anchor", "parked", "", "", "claude-sonnet", 0)
	parkedIdle["rig_parked"] = true
	parkedIdle["reason"] = "reusable"

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{held, reasoned, parkedIdle}, workQueueReading(0, 0, 0)))

	// The seats holding nothing, then the seat holding a bead, in the panel's
	// own order: the busy fold, the parked fold, then the idle fold.
	agents := workCells(t, dom, "wagent")
	if len(agents) != 3 {
		t.Fatalf("the panel drew %d agent cells, want 3", len(agents))
	}
	if agents[0].Text != "" || agents[1].Text != "" {
		t.Errorf("a seat holding nothing names a model: %q, %q", agents[0].Text, agents[1].Text)
	}
	if agents[2].Text != "flash" {
		t.Errorf("a seat holding a bead does not name the model it was dispatched with: %q", agents[2].Text)
	}

	beads := workCells(t, dom, "wbead")
	if len(beads) != 3 {
		t.Fatalf("the panel drew %d bead cells, want 3", len(beads))
	}
	if beads[0].Text != "its worktree needs recovery before reuse" {
		t.Errorf("a seat with no rig drops the reason it was read into: %q", beads[0].Text)
	}
	if !strings.Contains(beads[1].Text, "devops") {
		t.Errorf("a parked rig's seat holding nothing does not name its rig: %q", beads[1].Text)
	}
	if !strings.Contains(beads[1].Title, "reusable") {
		t.Errorf("the reason the parked seat was read into is not on hover: %q", beads[1].Title)
	}
	if !strings.Contains(beads[2].Text, "gt-70txs") {
		t.Errorf("the seat holding a bead does not name it: %q", beads[2].Text)
	}
}

// callWork draws both halves of what was the Work panel, the Polecats and the
// Beads panels, over one reading.
func callWork(t *testing.T, dom *pageDOM, state map[string]any) {
	t.Helper()
	dom.call(t, "renderPolecats", state)
	dom.call(t, "renderBeads", state)
}

// workText is the whole text the two panels drew.
func workText(t *testing.T, dom *pageDOM) string {
	t.Helper()

	return dom.element(t, "polecats").Text + dom.element(t, "beads").Text
}

// TestStepWispRetireTheBlockedLineCountsEveryBlockedBead drives the panel over
// a queue of 57 ready, 1 landing and 3 blocked, and reads the summary and the
// blocked line back (gt-bpnyfb): the line counts every blocked bead and names
// no leaked step wisp.
func TestStepWispRetireTheBlockedLineCountsEveryBlockedBead(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{
		seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", time.Minute),
	}, workQueueReading(57, 1, 3)))

	sum := workChild(t, dom, "wsum")
	for _, want := range []string{"1", "start now", "57", "ready"} {
		if !strings.Contains(sum.Text, want) {
			t.Errorf("the queue summary reads %q, want %q in it", sum.Text, want)
		}
	}
	if strings.Contains(sum.Text, "landing") {
		t.Errorf("the queue summary reads %q, want no landing tile: the fold header and the tab carry that count", sum.Text)
	}

	line := workChild(t, dom, "wblocked")
	if !strings.Contains(line.Text, "3 beads blocked") {
		t.Errorf("the blocked line reads %q, want it to count 3 beads blocked", line.Text)
	}
	if strings.Contains(line.Class, "warnc") {
		t.Errorf("a whole reading draws the blocked line in %q, want no warning class", line.Class)
	}
}

// TestTheBlockedLineNamesTheDeferredBeads drives the blocked line over a queue
// whose blocked list parks beads on a decision: it counts every blocked bead,
// names the deferred part on hover, and draws the old line for none (gt-2bhv03).
func TestTheBlockedLineNamesTheDeferredBeads(t *testing.T) {
	t.Parallel()

	const why = "deferred beads wait on a decision, not on a bead"
	tests := []struct {
		name     string
		deferred int
		sends    bool
		want     string
	}{
		{"deferred beads above zero", 9, true, "77 beads blocked (9 deferred)"},
		{"no deferred beads", 0, true, "77 beads blocked"},
		{"no deferred field", 0, false, "77 beads blocked"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			q := workQueueReading(57, 1, 77)
			if tt.sends {
				q["blocked_deferred"] = tt.deferred
			}
			dom := newPageDOM(t)
			callWork(t, dom, workState(nil, q))
			line := workChild(t, dom, "wblocked")
			if line.Text != tt.want {
				t.Errorf("the blocked line reads %q, want %q", line.Text, tt.want)
			}
			if got := strings.Contains(line.Title, why); got != (tt.deferred > 0) {
				t.Errorf("the blocked line's title reads %q, want the deferred reason only when deferred beads are named", line.Title)
			}
		})
	}
}

// TestTheWorkPanelFoldsTheWholeQueueList reads the queue list back as one
// disclosure inside the panel, open on a fresh page load (gt-u9o36).
func TestTheWorkPanelFoldsTheWholeQueueList(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{
		seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", time.Minute),
	}, workQueueReading(57, 1, 5)))

	list := workChild(t, dom, "wqueue")
	if list.Kids < 2 {
		t.Fatalf("the queue list is not a disclosure with a summary and a list: %+v", list)
	}
	open, err := dom.vm.RunString(`String(__byId["beads"].children.__arr.find(c => String(c.className).indexOf("wqueue") >= 0).open)`)
	if err != nil {
		t.Fatalf("reading the list's fold: %v", err)
	}
	if open.String() != "true" {
		t.Errorf("the queue list starts folded, want it open on the first render")
	}
	if !strings.Contains(list.Text, "the queue list · ") {
		t.Errorf("the list's summary reads %q", list.Text)
	}
}

// TestTheReadyTileAndQueueListNameWhatTheyCount drives the panel over a queue
// of 57 ready, 1 landing and 5 blocked beads, and reads back what the ready
// tile and the queue list say they count: the tile's hover names the kinds the
// ready count leaves out, and the list is titled the queue list with a hover
// that says which beads it does not hold (gt-3y3h8w).
func TestTheReadyTileAndQueueListNameWhatTheyCount(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{
		seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", time.Minute),
	}, workQueueReading(57, 1, 5)))

	tip := pageExpr(t, dom, `(() => {
		const sum = __byId["polecats"].children.__arr.concat(__byId["beads"].children.__arr).find(c => String(c.className).split(" ").indexOf("wsum") >= 0);
		return sum.children.__arr.find(t => t.children.__arr.some(k => k.textContent === "ready")).title;
	})()`)
	if !strings.Contains(tip, "bookkeeping records") || !strings.Contains(tip, "bd ready shows more") {
		t.Errorf("the ready tile's hover reads %q, want it to name the kinds the count leaves out", tip)
	}

	head := pageExpr(t, dom, `(() => {
		const d = __byId["beads"].children.__arr.find(c => String(c.className).indexOf("wqueue") >= 0);
		return d.children.__arr[0].textContent + "|" + d.children.__arr[0].title;
	})()`)
	if !strings.Contains(head, "the queue list · ") || strings.Contains(head, "the full queue list") || !strings.Contains(head, "beads in progress are in none of them") {
		t.Errorf("the list's summary and hover read %q, want the queue list titled and its hover saying what it leaves out", head)
	}
}

// TestTheWorkSummaryHasNoLandingTile draws the queue with 8 beads waiting to
// land and reads the summary row back: the ready tile stays, and no landing tile
// counts the waiting beads, since the Beads fold header and the tab already name
// that count. The fold header still reads "8 landing" (gt-0whtj6).
func TestTheWorkSummaryHasNoLandingTile(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	st := workState([]any{
		seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", time.Minute),
	}, workQueueReading(57, 8, 5))
	callWork(t, dom, st)

	tiles := summaryTiles(t, dom)
	if landing, ok := tiles["landing"]; ok {
		t.Errorf("the summary row draws a landing tile (%q), want the fold header and the tab to carry that count alone", landing)
	}
	if got := tiles["ready"]; got != "57" {
		t.Errorf("the ready tile reads %q, want 57", got)
	}
	renderWorkReading(t, dom, st)
	if summary := dom.fold(t, "beads").Summary; !strings.Contains(summary, "8 landing") {
		t.Errorf("the beads fold header reads %q, want it to still name 8 landing", summary)
	}
}

// summaryTiles is the Work summary row's tiles, label → count, read from the
// panel that holds the row. With a seat drawn the row sits under the Polecats
// panel, which workSummary does not search, so this looks in both panels the
// way TestTheReadyTileAndQueueListNameWhatTheyCount does.
func summaryTiles(t *testing.T, dom *pageDOM) map[string]string {
	t.Helper()

	v, err := dom.vm.RunString(`JSON.stringify((() => {
		const out = {};
		const sum = __byId["polecats"].children.__arr.concat(__byId["beads"].children.__arr).find(c => String(c.className).split(" ").indexOf("wsum") >= 0);
		if (sum) for (const x of sum.children) out[String(x.children[1].textContent)] = String(x.children[0].textContent);
		return out;
	})())`)
	if err != nil {
		t.Fatalf("reading the summary row's tiles: %v", err)
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading the summary row's tiles: %v", err)
	}
	return out
}

// TestTheBeadsNoteShowsTheDispatcherTickAge reads the Beads note back over a
// queue read 44 seconds old: a queue reading that carries the dispatcher's
// ledger stamp adds the tick's age after the queue read's, and one without a
// ledger adds nothing (gt-xzjepo).
func TestTheBeadsNoteShowsTheDispatcherTickAge(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		verdicts string
		want     string
	}{
		{"a ledger stamp adds the tick", base.Add(-49 * time.Second).Format(time.RFC3339), "queue read 44s ago · dispatcher tick 49s ago"},
		{"no ledger adds nothing", "", "queue read 44s ago"},
	}
	for _, tt := range tests {
		q := workQueueReading(57, 1, 3)
		q["at"] = base.Add(-44 * time.Second).Format(time.RFC3339)
		if tt.verdicts != "" {
			q["verdicts_at"] = tt.verdicts
		}
		st := workState([]any{}, q)
		st["reads"].(map[string]any)["queue"] = map[string]any{"at": q["at"], "every_sec": 60}

		dom := newPageDOM(t)
		workClock(t, dom, base)
		callWork(t, dom, st)
		if note := dom.element(t, "beadsnote").Text; note != tt.want {
			t.Errorf("%s: the Beads note reads %q, want %q", tt.name, note, tt.want)
		}
	}
}

// queueListOpen reads whether the Work panel's queue list is drawn open.
func queueListOpen(t *testing.T, dom *pageDOM) string {
	t.Helper()

	v, err := dom.vm.RunString(`String(__byId["beads"].children.__arr.find(c => String(c.className).indexOf("wqueue") >= 0).open)`)
	if err != nil {
		t.Fatalf("reading the list's fold: %v", err)
	}
	return v.String()
}

// TestTheWorkPanelKeepsTheQueueListClosedOnceAnOperatorClosesIt closes the
// list the way a click does and polls again: a poll that changed nothing
// leaves the element alone, and one that redraws the panel brings the list back
// closed, as the operator left it (gt-u9o36).
func TestTheWorkPanelKeepsTheQueueListClosedOnceAnOperatorClosesIt(t *testing.T) {
	t.Parallel()

	seats := func() []any {
		return []any{seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", time.Minute)}
	}
	st := workState(seats(), workQueueReading(57, 1, 5))

	dom := newPageDOM(t)
	callWork(t, dom, st)
	if got := queueListOpen(t, dom); got != "true" {
		t.Fatalf("the list reads open = %s on the first render, want true", got)
	}

	// A click on the summary: the stub flips open and fires the page's handler.
	if _, err := dom.vm.RunString(`(() => {
		const d = __byId["beads"].children.__arr.find(c => String(c.className).indexOf("wqueue") >= 0);
		globalThis.__queueList = d;
		__clickSummary(d);
	})()`); err != nil {
		t.Fatal(err)
	}
	if got := queueListOpen(t, dom); got != "false" {
		t.Fatalf("a click on the open list left it open = %s, want false", got)
	}

	callWork(t, dom, st)
	same, err := dom.vm.RunString(`String(__byId["beads"].children.__arr.find(c => String(c.className).indexOf("wqueue") >= 0) === globalThis.__queueList)`)
	if err != nil {
		t.Fatal(err)
	}
	if same.String() != "true" {
		t.Error("an unchanged poll rebuilt the queue list")
	}

	next := workState(seats(), workQueueReading(58, 1, 5))
	callWork(t, dom, next)
	redrawn, err := dom.vm.RunString(`String(__byId["beads"].children.__arr.find(c => String(c.className).indexOf("wqueue") >= 0) !== globalThis.__queueList)`)
	if err != nil {
		t.Fatal(err)
	}
	if redrawn.String() != "true" {
		t.Fatal("a changed reading did not redraw the list, so the test says nothing about the next poll")
	}
	if got := queueListOpen(t, dom); got != "false" {
		t.Errorf("the list reads open = %s after the operator closed it and a poll redrew it, want false", got)
	}
}

// TestTheWorkPanelSaysOneLineBeforeTheTownHasBeenRead drives the two panels with
// nothing read yet: each is its header and one short line, not a line per reader
// that has not come back (gt-vcr3z).
func TestTheWorkPanelSaysOneLineBeforeTheTownHasBeenRead(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	callWork(t, dom, map[string]any{})
	if p, b := dom.element(t, "polecats"), dom.element(t, "beads"); p.Kids != 1 || b.Kids != 1 || p.Text != "reading…" || b.Text != "reading the work queue…" {
		t.Errorf("the unread panels drew %d lines (%q) and %d lines (%q), want one short line each", p.Kids, p.Text, b.Kids, b.Text)
	}

	// A town whose seats read and whose queue did not says which half is
	// missing rather than drawing the queue as empty.
	dom = newPageDOM(t)
	callWork(t, dom, map[string]any{
		"summary": map[string]any{"seats_cap": 4},
		"polecats": []any{
			seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", time.Minute),
		},
	})
	if text := workText(t, dom); !strings.Contains(text, "reading the work queue…") {
		t.Errorf("a panel whose queue has not been read reads %q", text)
	}
}

// TestTheWorkRowsCannotOverflowTheirPanel pins the rule that keeps a seat's
// row inside its panel at every viewport from 1100 to 1920 px (gt-vcr3z). The
// unit tier has no browser, so the pin is the style itself: every column is a track that may shrink to nothing rather than
// a width a long bead title can push out, and a cell that runs out of room
// clips with an ellipsis instead of widening its neighbour.
func TestTheWorkRowsCannotOverflowTheirPanel(t *testing.T) {
	t.Parallel()

	row := cssRule(t, ".workrow")
	// The columns live on the table, not on a row: every row takes them from
	// that one template, so the header and the cells under it cannot start
	// their columns at different places (gt-n7yb8).
	if !strings.Contains(row, "grid-template-columns:subgrid") {
		t.Errorf("a seat's row lays out its own columns instead of the table's: %s", row)
	}
	cols := ""
	for _, decl := range strings.Split(cssRule(t, ".wtable"), ";") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(decl), "grid-template-columns:"); ok {
			cols = v
		}
	}
	if cols == "" {
		t.Fatal("the Work panel's seat table lays out no columns")
	}
	// Every track is named for the cell it holds, so the template states the
	// column order workHead and workRow draw instead of describing an order
	// the page no longer uses (gt-dp6u3 swapped the first two).
	var tracks, names []string
	for _, tok := range strings.Fields(cols) {
		if n, ok := strings.CutPrefix(tok, "["); ok {
			names = append(names, strings.TrimSuffix(n, "]"))
			continue
		}
		tracks = append(tracks, tok)
	}
	if got, want := strings.Join(names, " "), "polecat agent bead state age points"; got != want {
		t.Errorf("the seat table names its columns %q, want %q in the order the header draws them", got, want)
	}
	if len(tracks) != 6 {
		t.Errorf("the seat table lays out %d columns (%q), want six: polecat, agent, bead, state, age, points", len(tracks), cols)
	}
	flex := 0
	for _, track := range tracks {
		if !strings.HasPrefix(track, "minmax(0,") {
			t.Errorf("the column %q can be widened by its own content; a track must shrink to nothing instead", track)
			continue
		}
		if strings.HasSuffix(track, "1fr)") {
			flex++
		}
	}
	if flex != 1 {
		t.Errorf("the row gives %d columns what is left of the width, want exactly one (the bead and its title)", flex)
	}
	for _, want := range []string{"min-width:0", "overflow:hidden", "text-overflow:ellipsis", "white-space:nowrap"} {
		if !strings.Contains(cssRule(t, ".workrow>*"), want) {
			t.Errorf("a seat's cell carries no %q, so it can widen or overflow its panel", want)
		}
	}

	// The clipping above is only honest because the whole of a cell's text is
	// still readable: each cell carries it in its title attribute.
	if want := `const c = el("span", cls, text); if (tip) c.title = tip; tr.append(c); return c;`; !strings.Contains(pageFunc(t, "workRow"), want) {
		t.Errorf("a seat's cell does not carry its full text: %s", want)
	}
	if !strings.Contains(pageFunc(t, "workRow"), `bd.title = [p.bead, p.title].filter(Boolean).join(" ") + (p.description ? "\n\n" + p.description : "");`) {
		t.Error("a bead's cell does not carry the bead and its whole title, so a clipped title is lost")
	}
}

// TestTheWorkPanelShortensTheAgentButKeepsItsFullNameOnHover drives the panel
// over seats whose agents carry each provider prefix and names that carry none,
// and reads the Agent cell back against the polecat in its row. A claude- or
// deepseek- prefix goes from the cell when the rest is one of the model words;
// the two sandbox seats show their short names; any other name shows as it is,
// the retired seat names included; the tooltip keeps the whole name every time
// (gt-dp6u3, gt-2mnrl, gt-a12ozf).
func TestTheWorkPanelShortensTheAgentButKeepsItsFullNameOnHover(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{
		seat("gastown", "alpha", "working", "gt-a1", "sandboxed", "sbx-haiku", time.Minute),
		seat("gastown", "bravo", "working", "gt-a2", "haiku", "claude-haiku", time.Minute),
		seat("gastown", "charlie", "working", "gt-a3", "unprefixed", "gemini-pro", time.Minute),
		seat("gastown", "delta", "working", "gt-a4", "sandboxed k8s", "sbx-flash", time.Minute),
		seat("gastown", "echo", "working", "gt-a5", "sonnet", "claude-sonnet", time.Minute),
		seat("gastown", "foxtrot", "working", "gt-a6", "flash", "deepseek-flash", time.Minute),
		seat("gastown", "golf", "working", "gt-a7", "retired sandbox", "deepseek-flash-sandbox", time.Minute),
		seat("gastown", "hotel", "working", "gt-a8", "retired sandbox k8s", "deepseek-flash-sandbox-k8s", time.Minute),
		seat("gastown", "india", "working", "gt-a9", "a seat variant", "claude-opus-cycle", time.Minute),
	}, workQueueReading(0, 0, 0)))

	names := workCells(t, dom, "wname")
	agents := workCells(t, dom, "wagent")
	if len(names) != 9 || len(agents) != 9 {
		t.Fatalf("the panel drew %d polecat cells and %d agent cells, want 9 of each", len(names), len(agents))
	}
	byPolecat := map[string]drawn{}
	for i, n := range names {
		byPolecat[n.Text] = agents[i]
	}
	for _, c := range []struct{ polecat, shown, full string }{
		{"alpha", "haiku", "sbx-haiku"},
		{"delta", "flash", "sbx-flash"},
		{"bravo", "haiku", "claude-haiku"},
		{"echo", "sonnet", "claude-sonnet"},
		{"foxtrot", "flash", "deepseek-flash"},
		{"charlie", "gemini-pro", "gemini-pro"},
		{"golf", "deepseek-flash-sandbox", "deepseek-flash-sandbox"},
		{"hotel", "deepseek-flash-sandbox-k8s", "deepseek-flash-sandbox-k8s"},
		{"india", "claude-opus-cycle", "claude-opus-cycle"},
	} {
		got, ok := byPolecat[c.polecat]
		if !ok {
			t.Errorf("the panel drew no row for %s", c.polecat)
			continue
		}
		if got.Text != c.shown {
			t.Errorf("%s's agent cell reads %q, want %q", c.polecat, got.Text, c.shown)
		}
		if !strings.Contains(got.Title, c.full) {
			t.Errorf("%s's agent cell does not carry the full name %q on hover: %q", c.polecat, c.full, got.Title)
		}
	}
}

// TestTheWorkQueueScrollsOnlyItsBeadRows pins the queue list's scroll region:
// the caption and filter chips stay in view, and only the bead rows scroll
// inside their own bounded region (gt-dp6u3).
func TestTheWorkQueueScrollsOnlyItsBeadRows(t *testing.T) {
	t.Parallel()

	rows := cssRule(t, ".qrows")
	if !strings.Contains(rows, "max-height:70vh") || !strings.Contains(rows, "overflow:auto") {
		t.Errorf("the queue's bead rows do not scroll in a bounded region: %q", rows)
	}
	if strings.Contains(string(indexHTML), ".qlist{") {
		t.Error("the queue list has a rule of its own, which would scroll its caption and chips with its rows")
	}

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{
		seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", time.Minute),
	}, workQueueReading(1, 0, 0)))

	v, err := dom.vm.RunString(`JSON.stringify((() => {
		let list = null, region = null;
		(function walk(n) {
			for (const c of (n.children || [])) {
				if (String(c.className).split(" ").indexOf("qlist") >= 0) list = c;
				walk(c);
			}
		})(__byId["beads"]);
		const isRow = c => String(c.className).split(" ").indexOf("qrow") >= 0;
		region = list.children.__arr.find(c => String(c.className).split(" ").indexOf("qrows") >= 0);
		return {
			kids: list.children.__arr.map(c => String(c.className)),
			rowsDirect: list.children.__arr.filter(isRow).length,
			rowsInRegion: region ? region.children.__arr.filter(isRow).length : -1
		};
	})())`)
	if err != nil {
		t.Fatalf("reading the queue list's layout: %v", err)
	}
	var got struct {
		Kids         []string `json:"kids"`
		RowsDirect   int      `json:"rowsDirect"`
		RowsInRegion int      `json:"rowsInRegion"`
	}
	if err := json.Unmarshal([]byte(v.String()), &got); err != nil {
		t.Fatalf("reading the queue list's layout: %v", err)
	}
	if got.RowsDirect != 0 {
		t.Errorf("%d bead rows sit outside the region that scrolls", got.RowsDirect)
	}
	if got.RowsInRegion != 1 {
		t.Errorf("the scrolling region holds %d bead rows, want the one ready bead", got.RowsInRegion)
	}
	if n := len(got.Kids); n == 0 || got.Kids[n-1] != "qrows" {
		t.Fatalf("the queue list's last child is not the scrolling rows region: %v", got.Kids)
	}
	fixed := strings.Join(got.Kids[:len(got.Kids)-1], " ")
	// The caption wears a class of its own: the generic "empty" one also marks
	// the "nothing matches these filters" placeholder inside the scrolling rows,
	// so a test looking for it would pass on a queue list with no caption at
	// all. Since gt-mxn86 the caption rides inside the "qhint" disclosure, which
	// is what has to stay above the scrolling rows.
	for _, want := range []string{"qtabs", "qhint"} {
		if !strings.Contains(fixed, want) {
			t.Errorf("the queue list draws no %s above its scrolling rows, so it scrolls out of view: %v", want, got.Kids)
		}
	}
}

// queueHelp is the queue list's help as a test reads it back: how many
// disclosures the list drew, the one's tag, open state and summary, and the
// caption element inside it. Covered walks up from that caption for a closed
// details, which is the browser's rule for what a shut disclosure draws.
type queueHelp struct {
	Hints    int    `json:"hints"`
	Tag      string `json:"tag"`
	Open     bool   `json:"open"`
	Summary  string `json:"summary"`
	Captions int    `json:"captions"`
	InHint   bool   `json:"inHint"`
	Covered  bool   `json:"covered"`
	Text     string `json:"text"`
}

// workQueueHelp reads the help disclosure the queue list drew under #work.
func workQueueHelp(t *testing.T, dom *pageDOM) queueHelp {
	t.Helper()

	v, err := dom.vm.RunString(`JSON.stringify((() => {
		const cls = (e, c) => String(e.className).split(" ").indexOf(c) >= 0;
		const under = (n, fn) => { for (const c of (n.children || [])) { fn(c); under(c, fn); } };
		let list = null;
		under(__byId["beads"], c => { if (cls(c, "qlist")) list = c; });
		if (!list) return {hints: 0, captions: 0};
		const all = [];
		under(list, c => all.push(c));
		const hints = all.filter(c => cls(c, "qhint"));
		const caps = all.filter(c => cls(c, "qcaption"));
		const hint = hints.length === 1 ? hints[0] : null;
		const sum = hint ? hint.children.__arr.find(c => c.tagName === "SUMMARY") : null;
		const cap = hint ? hint.children.__arr.find(c => cls(c, "qcaption")) : null;
		const covered = e => {
			for (let p = e.parentNode; p; p = p.parentNode) if (p.tagName === "DETAILS" && !p.open) return true;
			return false;
		};
		return {
			hints: hints.length, tag: hint ? hint.tagName : "", open: hint ? !!hint.open : false,
			summary: sum ? sum.textContent : "",
			captions: caps.length,
			inHint: !!cap && caps.length === 1,
			covered: cap ? covered(cap) : false,
			text: cap ? cap.textContent : ""
		};
	})())`)
	if err != nil {
		t.Fatalf("reading the queue list's help: %v", err)
	}
	var h queueHelp
	if err := json.Unmarshal([]byte(v.String()), &h); err != nil {
		t.Fatalf("reading the queue list's help: %v", err)
	}
	return h
}

// TestWorkQueueHelpIsADisclosureClosedByDefault drives the queue list: the
// help paragraph sits inside one closed disclosure beside the tabs, the browser
// draws nothing of it until the operator opens it, and the caption then reads
// word for word (gt-mxn86).
func TestWorkQueueHelpIsADisclosureClosedByDefault(t *testing.T) {
	t.Parallel()

	readyHelp := "Open beads with nothing blocking them. Only the green “ready” ones are taken by the spec dispatcher: shaped, unassigned, not an epic, and in a rig that is not parked. Beads held by an assignee wait for that person; beads in parked rigs wait until the rig is re-enabled. Beads in the town store are never taken: the dispatcher reads each rig's store only, so they wait under their own chip."

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{
		seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", time.Minute),
	}, workQueueReading(57, 1, 3)))

	h := workQueueHelp(t, dom)
	if h.Hints != 1 {
		t.Fatalf("the queue list draws %d help disclosures, want one", h.Hints)
	}
	if h.Tag != "DETAILS" {
		t.Errorf("the help is a %s, want a details element the browser folds", h.Tag)
	}
	if words := strings.Fields(h.Summary); len(words) != 1 {
		t.Errorf("the disclosure's summary reads %q, want one word", h.Summary)
	}
	if h.Open {
		t.Error("the help starts open; it takes the place of rows the operator reads")
	} else if !h.Covered {
		t.Error("the caption is drawn while the help's disclosure is closed")
	}
	if !h.InHint {
		t.Errorf("the caption is not the one element inside the help disclosure (%d captions), so it is drawn outside it", h.Captions)
	}
	if h.Text != readyHelp {
		t.Errorf("the help reads %q, want the caption word for word: %q", h.Text, readyHelp)
	}
	// The rest of the panel is still drawn beside the folded help: the seats,
	// their summary, the blocked line and the queue list each keep their place.
	if rows := workRows(t, dom); len(rows) < 2 {
		t.Errorf("the panel drew %d seat rows, want the header and a seat", len(rows))
	}
	for _, class := range []string{"wsum", "wblocked", "wqueue"} {
		workChild(t, dom, class)
	}

	// A click on the summary is the operator opening it: the caption is then
	// the element the browser draws, unchanged.
	if _, err := dom.vm.RunString(`(() => {
		const cls = (e, c) => String(e.className).split(" ").indexOf(c) >= 0;
		let hint = null;
		(function walk(n) {
			for (const c of (n.children || [])) { if (cls(c, "qhint")) hint = c; walk(c); }
		})(__byId["beads"]);
		if (!hint) throw new Error("the queue list drew no help disclosure");
		__clickSummary(hint);
	})()`); err != nil {
		t.Fatal(err)
	}
	h = workQueueHelp(t, dom)
	if !h.Open {
		t.Error("a click on the help's summary left it closed")
	} else if h.Covered {
		t.Error("the opened help's caption is covered by a closed disclosure")
	}
	if h.Text != readyHelp {
		t.Errorf("the opened help reads %q, want the caption unchanged", h.Text)
	}
}

// TestWorkQueueHelpStaysOpenAcrossRedraw opens the queue help and then redraws
// the panel the way the next poll does: the redraw rebuilds the queue list, and
// the help must come back open rather than snap shut under the operator's
// click (gt-mxn86).
func TestWorkQueueHelpStaysOpenAcrossRedraw(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{
		seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", time.Minute),
	}, workQueueReading(57, 1, 3)))
	before := workChild(t, dom, "wsum")
	if !strings.Contains(before.Text, "57ready") {
		t.Fatalf("the queue summary reads %q, want the 57 the first reading carried", before.Text)
	}

	if _, err := dom.vm.RunString(`(() => {
		const cls = (e, c) => String(e.className).split(" ").indexOf(c) >= 0;
		let hint = null;
		(function walk(n) {
			for (const c of (n.children || [])) { if (cls(c, "qhint")) hint = c; walk(c); }
		})(__byId["beads"]);
		if (!hint) throw new Error("the queue list drew no help disclosure");
		__clickSummary(hint);
	})()`); err != nil {
		t.Fatal(err)
	}

	// A poll brings a new reading, so the panel redraws and builds the queue
	// list and its help from scratch.
	callWork(t, dom, workState([]any{
		seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", time.Minute),
	}, workQueueReading(58, 1, 3)))
	after := workChild(t, dom, "wsum")
	if !strings.Contains(after.Text, "58ready") {
		t.Fatalf("the queue summary reads %q after a new reading, want the 58 that proves the panel redrew", after.Text)
	}

	h := workQueueHelp(t, dom)
	if !h.Open {
		t.Error("the redraw closed the help the operator had opened")
	} else if h.Covered {
		t.Error("the opened help's caption is covered by a closed disclosure")
	}
}

// TestBeadsIsAGridPanelAndLandingsStaysLast reads the embedded page: Beads is an
// ordinary panel of the dashboard's grid, under Cost, with no .pair wrapper or
// rule left; Cost sits under System updates and Beads ends the left column, and
// Landings is still the page's last block. The Polecats half moved into the
// Landings block (TestPolecatsIsInLandingsBetweenItsFiguresAndRows)
// (gt-sfpm6, gt-vcr3z, gt-lpo20, gt-z8ko31, gt-jhhg6y).
func TestBeadsIsAGridPanelAndLandingsStaysLast(t *testing.T) {
	t.Parallel()

	page := string(indexHTML)
	for _, gone := range []string{`id="seats"`, `id="queuenote"`, `id="seatsnote"`, "<h2>Work", `data-fold="work"`, `id="work"`, `id="worknote"`, "<h2>Work queue", "renderSeats", "renderQueue", "function renderWork", `class="pair"`, ".pair{"} {
		if strings.Contains(page, gone) {
			t.Errorf("index.html still carries %q", gone)
		}
	}
	cols := strings.Split(page, `<div class="col">`)
	if len(cols) != 3 {
		t.Fatalf("index.html splits into %d columns, want 2", len(cols)-1)
	}
	// The Beads panel sits in the left column directly under Cost, which sits
	// under System updates; the rows below pin both pairs and Beads as the
	// column's last. The Polecats section is no longer a grid panel: it sits in
	// the Landings body (TestPolecatsIsInLandingsBetweenItsFiguresAndRows).
	for _, tc := range []struct {
		key, before string
		column      string
		last        bool
	}{
		{"cost", "systemupdates", cols[1], false},
		// Beads sits directly under Cost and ends the left column (gt-jhhg6y).
		{"beads", "cost", cols[1], true},
	} {
		at := strings.Index(tc.column, `data-fold="`+tc.key+`"`)
		if at < 0 {
			t.Errorf("the %s section is not in its column", tc.key)
			continue
		}
		if before := strings.Index(tc.column, `data-fold="`+tc.before+`"`); before < 0 || before > at {
			t.Errorf("the %s section does not follow the %s section in its column", tc.key, tc.before)
		}
		if tc.last && strings.Contains(tc.column[at:], "<section") {
			t.Errorf("the %s section is not the last section of its column", tc.key)
		}
		if got := strings.Count(page, `data-fold="`+tc.key+`"`); got != 1 {
			t.Errorf("the page folds %d sections under %q, want one", got, tc.key)
		}
		// at is an offset into the column, so read the tag from the column too.
		tag := tc.column[at:]
		end := strings.Index(tag, ">")
		if end < 0 {
			t.Fatalf("the %s section's tag never closes", tc.key)
		}
		if strings.Contains(tag[:end], "data-default-collapsed") {
			t.Errorf("the %s section carries data-default-collapsed; its closed default is FOLD_DEFAULT_OPEN leaving it out", tc.key)
		}
	}
	// Landings is still the one full-width block after the grid, last on the page.
	at := strings.Index(page, `<section id="trendsec" class="wide" data-fold="landings" hidden>`)
	if at < 0 {
		t.Fatal("the page has no Landings section below the grid")
	}
	if gridAt := strings.Index(page, `<div class="grid">`); gridAt < 0 || gridAt > at {
		t.Fatal("the Landings section does not follow the panel grid")
	}
	checkLandingsIsLastBlock(t, page)
	// Each panel draws its own half.
	if !strings.Contains(page, "workSeats(box, s, pcs, rSeats);") || !strings.Contains(page, "workQueue(box, s, q, rQueue);") {
		t.Error("the panels do not draw the seats and the queue they replaced")
	}
}

// workClock pins the page's clock to at, so a test moves time itself instead of
// reading the machine's.
func workClock(t *testing.T, dom *pageDOM, at time.Time) {
	t.Helper()

	if _, err := dom.vm.RunString(`Date.now = () => ` + strconv.FormatInt(at.UnixMilli(), 10)); err != nil {
		t.Fatalf("pinning the page's clock: %v", err)
	}
}

// workCells reads the text, class and title of every cell of class cls in the
// seat rows, in the order the panel drew them.
func workCells(t *testing.T, dom *pageDOM, cls string) []drawn {
	t.Helper()

	v, err := dom.vm.RunString(`JSON.stringify((() => {
		const out = [];
		(function walk(n) {
			for (const c of (n.children || [])) {
				if (String(c.className).split(" ").indexOf("workrow") >= 0) {
					const x = c.children.__arr.find(k => String(k.className).split(" ").indexOf(` + quoteJS(cls) + `) >= 0);
					if (x) out.push({text: x.textContent, class: x.className, title: x.title});
				}
				walk(c);
			}
		})(__byId["polecats"]);
		return out;
	})())`)
	if err != nil {
		t.Fatalf("reading the %s cells: %v", cls, err)
	}
	var out []drawn
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading the %s cells: %v", cls, err)
	}
	return out
}

// TestTheWorkPanelColumnIsModel: a seat holding a bead draws the model its agent
// names, and a seat with a session that recorded no agent draws "–" with the
// tooltip saying so (gt-gl6o0v). The Model heading is asserted by
// TestTheWorkPanelDrawsARowPerSeat.
func TestTheWorkPanelColumnIsModel(t *testing.T) {
	t.Parallel()

	withAgent := seat("gastown", "nux", "working", "gt-gl6o0v", "a seat keeps its model", "claude-sonnet", time.Minute)
	noAgent := seat("gastown", "dementus", "working", "gt-wkqzj8", "a seat that recorded no agent", "", time.Minute)

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{withAgent, noAgent}, workQueueReading(1, 0, 0)))

	agents := workCells(t, dom, "wagent")
	if len(agents) != 2 {
		t.Fatalf("the panel drew %d agent cells, want 2", len(agents))
	}
	if agents[0].Text != "–" {
		t.Errorf("a seat whose session recorded no agent draws %q, want the dash", agents[0].Text)
	}
	if want := "its session recorded no agent"; !strings.Contains(agents[0].Title, want) {
		t.Errorf("the dash does not say why it is blank: %q", agents[0].Title)
	}
	if agents[1].Text != "sonnet" {
		t.Errorf("a seat holding a bead draws %q, want the model name sonnet", agents[1].Text)
	}
}

// TestTheWorkPanelMovesItsAgesBetweenPolls redraws an unchanged reading ten
// minutes later and reads the age cell back: the bead has been on the seat ten
// minutes longer, the cell wears the warning once its session has been silent
// for ten, and the row is the same element, so a poll that changed nothing
// does not rebuild the list an operator is reading.
func TestTheWorkPanelMovesItsAgesBetweenPolls(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	p := seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", 12*time.Minute)
	at := base.Add(-time.Minute).Format(time.RFC3339)
	p["slung"], p["last_active"] = base.Add(-12*time.Minute).Format(time.RFC3339), at
	st := workState([]any{p}, workQueueReading(57, 1, 3))
	st["summary_at"] = base.Format(time.RFC3339)
	for _, r := range st["reads"].(map[string]any) {
		r.(map[string]any)["at"] = base.Format(time.RFC3339)
	}

	dom := newPageDOM(t)
	workClock(t, dom, base)
	callWork(t, dom, st)
	// The seat's row, the one after the header in the table.
	if _, err := dom.vm.RunString(`globalThis.__seatRow = __byId["polecats"].children[0].children[1]`); err != nil {
		t.Fatal(err)
	}
	if got := workCells(t, dom, "wnum"); len(got) != 1 || got[0].Text != "12m" || strings.Contains(got[0].Class, "warnc") {
		t.Fatalf("the age cell reads %+v before the clock moves, want 12m and no warning", got)
	}

	workClock(t, dom, base.Add(10*time.Minute))
	callWork(t, dom, st)
	got := workCells(t, dom, "wnum")
	if len(got) != 1 || got[0].Text != "22m" {
		t.Errorf("the age cell reads %+v ten minutes on, want 22m", got)
	}
	if !strings.Contains(got[0].Class, "warnc") || !strings.Contains(got[0].Title, "last printed 11m ago") {
		t.Errorf("the age cell reads %+v: want the warning and the silence in its title", got[0])
	}
	same, err := dom.vm.RunString(`String(__byId["polecats"].children[0].children[1] === globalThis.__seatRow)`)
	if err != nil {
		t.Fatal(err)
	}
	if same.String() != "true" {
		t.Error("an unchanged reading rebuilt the seat's row instead of moving its age in place")
	}
}

// TestTheQueuedRowAgesTheWaitTheLandingsPanelShows draws one queued seat and
// the Landings pane over the same bead: the seat has held it a quarter of an
// hour, but it was submitted three minutes ago, and both panels must say three
// minutes. The same submit dates both — the bead's last write — so the seat's
// age keeps the hook time in its tooltip rather than standing in the cell
// (gt-iv7jf).
func TestTheQueuedRowAgesTheWaitTheLandingsPanelShows(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	submitted := base.Add(-3 * time.Minute).Format(time.RFC3339)
	p := seat("gastown", "dementus", "queued", "gt-iv7jf", "the wait", "deepseek-flash", 15*time.Minute)
	p["slung"], p["state_since"] = base.Add(-15*time.Minute).Format(time.RFC3339), submitted
	p["last_active"] = base.Add(-time.Minute).Format(time.RFC3339)
	q := workQueueReading(0, 1, 0)
	q["landing"] = []any{map[string]any{
		"id": "gt-iv7jf", "rig": "gastown", "title": "the wait",
		"assignee": "gastown/polecats/dementus", "updated_at": submitted,
	}}
	st := workState([]any{p}, q)
	st["summary_at"], st["queue"].(map[string]any)["at"] = base.Format(time.RFC3339), base.Format(time.RFC3339)
	for _, r := range st["reads"].(map[string]any) {
		r.(map[string]any)["at"] = base.Format(time.RFC3339)
	}

	dom := newPageDOM(t)
	workClock(t, dom, base)
	callWork(t, dom, st)
	dom.call(t, "renderTrend", st)

	cells := workCells(t, dom, "wnum")
	if len(cells) != 1 {
		t.Fatalf("the panel drew %d age cells, want 1", len(cells))
	}
	// The Landings body holds the Polecats section first, then the waiting
	// bead's When cell: the panel's caption, then the scroll box that holds the
	// table, then the header row, then this bead.
	when := dom.descend(t, "trend", 1, 1, 0, 1, 0)
	if cells[0].Text != "3m" || when.Text != "waiting 3m" {
		t.Errorf("the Work row reads %q and the Landings row %q, want the same 3m wait", cells[0].Text, when.Text)
	}
	if !strings.Contains(cells[0].Title, "in queued for 3m") || !strings.Contains(cells[0].Title, "dispatched 15m ago") {
		t.Errorf("the age cell's title reads %q, want the state's clock and the dispatch time", cells[0].Title)
	}
}

// TestTheWorkPanelWarnsASpawningRowPastFiveMinutes drives a seat slung six
// minutes ago and one slung two minutes ago: a spawning row past five minutes
// is not starting, so its age wears the warning colour and says so in words,
// while a younger one reads plain (gt-iv7jf).
func TestTheWorkPanelWarnsASpawningRowPastFiveMinutes(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	slung := func(name, bead string, ago time.Duration) map[string]any {
		p := seat("gastown", name, "spawning", bead, "a sling", "deepseek-flash", ago)
		p["slung"], p["last_active"] = base.Add(-ago).Format(time.RFC3339), base.Add(-ago).Format(time.RFC3339)
		return p
	}
	stuck, young := slung("dementus", "gt-1", 6*time.Minute), slung("furiosa", "gt-2", 2*time.Minute)

	dom := newPageDOM(t)
	workClock(t, dom, base)
	callWork(t, dom, workState([]any{stuck, young}, workQueueReading(0, 0, 0)))

	cells := workCells(t, dom, "wnum")
	if len(cells) != 2 {
		t.Fatalf("the panel drew %d age cells, want 2", len(cells))
	}
	if cells[0].Text != "6m" || !strings.Contains(cells[0].Class, "warnc") || !strings.Contains(cells[0].Title, "still spawning after 6m") {
		t.Errorf("the six-minute spawning row reads %+v, want 6m warned and told why", cells[0])
	}
	if cells[1].Text != "2m" || strings.Contains(cells[1].Class, "warnc") || strings.Contains(cells[1].Title, "still spawning") {
		t.Errorf("the two-minute spawning row reads %+v, want 2m plain", cells[1])
	}
}

// TestTheWorkPanelNamesTheLandingsAndOrdersTheIdleByThem reads the polecat's
// cell of a seat that landed beads: its title carries the 24-hour landings the
// old table drew as columns, and the idle seats are folded most-landed first.
func TestTheWorkPanelNamesTheLandingsAndOrdersTheIdleByThem(t *testing.T) {
	t.Parallel()

	busy := seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", time.Minute)
	busy["landed_24h"], busy["approved_24h"], busy["avg_score_24h"] = 4, 3, 0.8
	quiet := seat("gastown", "aaa", "idle", "", "", "", 0)
	busyIdle := seat("gastown", "zzz", "idle", "", "", "", 0)
	busyIdle["landed_24h"], busyIdle["approved_24h"] = 2, 2

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{busy, quiet, busyIdle}, workQueueReading(1, 0, 0)))

	names := workCells(t, dom, "wname")
	if len(names) != 3 {
		t.Fatalf("the panel drew %d polecat cells, want 3", len(names))
	}
	if want := "gastown/dementus · landed 4 in 24h, om approved 75%, average score 0.80"; names[0].Title != want {
		t.Errorf("the busy seat's polecat title reads %q, want %q", names[0].Title, want)
	}
	if names[1].Text != "zzz" || names[2].Text != "aaa" {
		t.Errorf("the idle seats are folded %q then %q, want the one that landed first", names[1].Text, names[2].Text)
	}
	if names[2].Title != "gastown/aaa" {
		t.Errorf("a seat with no landings carries %q in its title, want only its rig/name", names[2].Title)
	}
}

// TestTheWorkPanelBlockedLineIsNeverCleanOverAnIncompleteReading drives the
// blocked line over the readings that cannot support a count: a queue read that
// failed, a server that sent no count, and a store that could not be read. Each
// says so in the warning colour rather than drawing "0 beads blocked".
func TestTheWorkPanelBlockedLineIsNeverCleanOverAnIncompleteReading(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC().Format(time.RFC3339)
	failed := func(s map[string]any) {
		s["reads"].(map[string]any)["queue"] = map[string]any{"at": now, "every_sec": 60, "error": true, "stale": true}
	}
	tests := []struct {
		name    string
		mutate  func(s map[string]any)
		want    []string
		notWant []string
	}{
		{"the queue read failed", failed, []string{"blocked: unavailable", "the queue read failed"}, []string{"beads blocked"}},
		{"no count was sent", func(s map[string]any) {
			delete(s["queue"].(map[string]any), "blocked_total")
		}, []string{"blocked: unavailable", "no blocked count"}, []string{"beads blocked", "0"}},
		{"a store could not be read", func(s map[string]any) {
			s["queue"].(map[string]any)["unreadable"] = []any{"beads"}
		}, []string{"at least 3 beads blocked", "beads unreadable"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			st := workState([]any{seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", time.Minute)}, workQueueReading(57, 1, 3))
			tt.mutate(st)
			dom := newPageDOM(t)
			callWork(t, dom, st)
			line := workChild(t, dom, "wblocked")
			if !strings.Contains(line.Class, "warnc") {
				t.Errorf("the blocked line wears %q, want the warning class", line.Class)
			}
			for _, w := range tt.want {
				if !strings.Contains(line.Text, w) {
					t.Errorf("the blocked line reads %q, want %q in it", line.Text, w)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(line.Text, w) {
					t.Errorf("the blocked line reads %q, want no %q in it", line.Text, w)
				}
			}
		})
	}
}

// TestThePolecatsAndBeadsPanelsEachWearTheirOwnRead drives both panels over each
// pairing of a fresh, an aged and a failed read of the seats and of the queue,
// and reads back each panel's note words, colour and greying: Polecats follows
// the seats read alone and Beads the queue read alone, so one stale source does
// not grey the other's panel (gt-sfpm6; it was the worse of the two when the
// Work panel joined them).
func TestThePolecatsAndBeadsPanelsEachWearTheirOwnRead(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC().Format(time.RFC3339)
	fresh := map[string]any{"at": now, "every_sec": 60}
	aged := map[string]any{"at": now, "every_sec": 60, "stale": true}
	failed := map[string]any{"at": now, "every_sec": 60, "stale": true, "error": true}
	type want struct {
		class  string
		note   []string
		greyed bool
	}
	tests := []struct {
		name         string
		seats, queue map[string]any
		polecats     want
		beads        want
	}{
		{"both fresh", fresh, fresh, want{"r", nil, false}, want{"r", nil, false}},
		{"seats aged", aged, fresh, want{"r warnc", []string{"the seats read is old"}, true}, want{"r", nil, false}},
		{"queue failed", fresh, failed, want{"r", nil, false}, want{"r badc", []string{"the queue read failed"}, true}},
		{"seats aged and queue failed", aged, failed, want{"r warnc", []string{"the seats read is old"}, true}, want{"r badc", []string{"the queue read failed"}, true}},
		{"seats failed and queue aged", failed, aged, want{"r badc", []string{"the seats read failed"}, true}, want{"r warnc", []string{"the queue read is old"}, true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			st := workState([]any{seat("gastown", "dementus", "working", "gt-vcr3z", "one Work panel", "deepseek-flash", time.Minute)}, workQueueReading(57, 1, 3))
			st["reads"] = map[string]any{"seats": tt.seats, "queue": tt.queue}
			dom := newPageDOM(t)
			callWork(t, dom, st)
			for _, p := range []struct {
				id, note string
				want     want
			}{{"polecats", "polecatsnote", tt.polecats}, {"beads", "beadsnote", tt.beads}} {
				note := dom.element(t, p.note)
				if note.Class != p.want.class {
					t.Errorf("%s: the note wears %q, want %q", p.id, note.Class, p.want.class)
				}
				for _, w := range p.want.note {
					if !strings.Contains(note.Text, w) {
						t.Errorf("%s: the note reads %q, want %q in it", p.id, note.Text, w)
					}
				}
				if got := strings.Contains(dom.element(t, p.id).Class, "stale"); got != p.want.greyed {
					t.Errorf("%s: the panel greyed = %v, want %v", p.id, got, p.want.greyed)
				}
			}
		})
	}
}

// TestTheWorkPanelSaysWhyItHasNoSeats drives the panel with no polecats: a
// seats read that failed says unavailable, and one that read fine says there
// are none.
func TestTheWorkPanelSaysWhyItHasNoSeats(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC().Format(time.RFC3339)
	for name, tc := range map[string]struct {
		seats map[string]any
		want  string
	}{
		"failed": {map[string]any{"at": now, "every_sec": 60, "stale": true, "error": true}, "unavailable — the seats read failed or went stale"},
		"fresh":  {map[string]any{"at": now, "every_sec": 60}, "no polecats"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			st := workState([]any{}, workQueueReading(1, 0, 0))
			st["reads"] = map[string]any{"seats": tc.seats, "queue": map[string]any{"at": now, "every_sec": 60}}
			dom := newPageDOM(t)
			callWork(t, dom, st)
			if text := workText(t, dom); !strings.Contains(text, tc.want) {
				t.Errorf("a panel with no seats reads %q, want %q in it", text, tc.want)
			}
		})
	}
}

// beadTips reads the hover of every seat row's bead cell, in the order the
// rows are drawn, folded rows included.
func beadTips(t *testing.T, dom *pageDOM) []string {
	t.Helper()

	v, err := dom.vm.RunString(`JSON.stringify((() => {
		const out = [];
		(function walk(n) {
			for (const c of (n.children || [])) {
				if (String(c.className).split(" ").indexOf("workrow") >= 0) {
					out.push(c.children.__arr.filter(x => String(x.className).split(" ").indexOf("wbead") >= 0).map(x => x.title)[0] || "");
				}
				walk(c);
			}
		})(__byId["polecats"]);
		return out;
	})())`)
	if err != nil {
		t.Fatalf("reading the seat rows' bead hovers: %v", err)
	}
	var out []string
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading the seat rows' bead hovers: %v", err)
	}
	return out
}

// TestTheWorkPanelShowsTheBeadsDescriptionOnHover drives the panel over a seat
// whose bead has a description and one whose bead has none: the first's bead
// cell hovers as its id, title and description, the second's as its id and
// title alone, and the row's text and column count do not change (gt-kk6gb).
func TestTheWorkPanelShowsTheBeadsDescriptionOnHover(t *testing.T) {
	t.Parallel()

	described := seat("gastown", "dementus", "working", "gt-kk6gb", "hover shows more", "deepseek-flash", time.Minute)
	described["description"] = "After this lands, hovering the bead shows its description."
	bare := seat("gastown", "furiosa", "stalled", "gt-bare", "no description here", "", 0)

	dom := newPageDOM(t)
	callWork(t, dom, workState([]any{described, bare}, workQueueReading(1, 0, 0)))

	tips := beadTips(t, dom)
	if len(tips) != 3 {
		t.Fatalf("the panel drew %d rows (%v), want a header and two seats", len(tips), tips)
	}
	if want := "gt-kk6gb hover shows more\n\nAfter this lands, hovering the bead shows its description."; !contains(tips, want) {
		t.Errorf("the bead cells hover as %q, want one to read %q", tips, want)
	}
	if !contains(tips, "gt-bare no description here") {
		t.Errorf("a bead with no description must hover as its title alone, got %q", tips)
	}
	for _, row := range workRows(t, dom)[1:] {
		if len(row) != 6 {
			t.Errorf("a seat's row has %d cells (%v), want six: the five as before and Points", len(row), row)
		}
		if strings.Contains(strings.Join(row, " "), "After this lands") {
			t.Errorf("the description must stay in the hover, not the row's text: %v", row)
		}
	}
}

// TestTheWorkPanelRedrawsWhenABeadsDescriptionChanges: the panel is left alone
// while its key is unchanged, so an edited description must change the key or
// the hover would keep the old text until something else moved (gt-kk6gb).
func TestTheWorkPanelRedrawsWhenABeadsDescriptionChanges(t *testing.T) {
	t.Parallel()

	one := seat("gastown", "dementus", "working", "gt-kk6gb", "hover shows more", "deepseek-flash", time.Minute)
	one["description"] = "first"
	dom := newPageDOM(t)
	s := workState([]any{one}, workQueueReading(1, 0, 0))
	callWork(t, dom, s)

	one["description"] = "second"
	callWork(t, dom, s)
	if tips := beadTips(t, dom); len(tips) != 2 || !strings.HasSuffix(tips[1], "second") {
		t.Errorf("after the description changed the bead cell hovers as %q, want it to end with the new text", tips)
	}
}

// TestTheWorkPanelRedrawsWhenACommaMovesBetweenTitleAndDescription: the panel's
// key must tell apart two seats whose fields join to the same text, or a
// description edit that only moves a comma would keep the old hover (gt-noda1).
func TestTheWorkPanelRedrawsWhenACommaMovesBetweenTitleAndDescription(t *testing.T) {
	t.Parallel()

	one := seat("gastown", "dementus", "working", "gt-noda1", "a,b", "deepseek-flash", time.Minute)
	one["description"] = "c"
	dom := newPageDOM(t)
	s := workState([]any{one}, workQueueReading(1, 0, 0))
	callWork(t, dom, s)

	one["title"] = "a"
	one["description"] = "b,c"
	callWork(t, dom, s)
	if tips := beadTips(t, dom); len(tips) != 2 || tips[1] != "gt-noda1 a\n\nb,c" {
		t.Errorf("after a comma moved from the title to the description the bead cell hovers as %q, want gt-noda1 a, a blank line and b,c", tips)
	}
}

// TestTheWorkPanelRedrawsWhenASeatsRigIsParked: a park moves a seat holding
// work into the parked fold while the disposition's reason stands — nothing
// else in the reading changes — so the panel's key carries rig_parked on its
// own, or the row stays in the fold it was drawn in until something else moves
// (gt-u53jg).
func TestTheWorkPanelRedrawsWhenASeatsRigIsParked(t *testing.T) {
	t.Parallel()

	held := seat("gastown", "dementus", "working", "gt-u53jg", "a park its reason does not mirror", "deepseek-flash", time.Minute)
	dom := newPageDOM(t)
	s := workState([]any{held}, workQueueReading(1, 0, 0))
	callWork(t, dom, s)
	fold := "1 in parked rigs (stood down on purpose; not alerts)"
	if text := workText(t, dom); strings.Contains(text, fold) {
		t.Fatalf("the seat is folded as parked before its rig was parked: %q", text)
	}

	held["rig_parked"] = true
	callWork(t, dom, s)
	if text := workText(t, dom); !strings.Contains(text, fold) {
		t.Errorf("after only the rig was parked the panel still draws %q, want the seat under %q", text, fold)
	}

	delete(held, "rig_parked")
	callWork(t, dom, s)
	if text := workText(t, dom); strings.Contains(text, fold) {
		t.Errorf("after only the rig was unparked the panel still draws %q, want the seat back with the seats holding work", text)
	}
}
