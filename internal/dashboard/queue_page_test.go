package dashboard

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// TestWorkQueueOpensOnAllStoresDispatchable reads the embedded page (gt-x9gk4):
// the work queue is what the operator reloads all day, so it opens on every
// store with the dispatchable chip on — the view he works from — rather than
// on one rig with every shape. Both defaults live in named constants, and the
// fallback that catches a chosen store with no rows survives (gt-fi93j).
func TestWorkQueueOpensOnAllStoresDispatchable(t *testing.T) {
	t.Parallel()

	page := string(indexHTML)
	for _, want := range []string{
		`const DEFAULT_QRIG = "all";`,
		`const DEFAULT_QSHAPE = "ok";`,
		"let qRig = DEFAULT_QRIG;",
		"let qShape = DEFAULT_QSHAPE;",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html has no %q", want)
		}
	}

	body := queueListFunc(t)
	if want := `qRig !== "all" && !rigs[qRig]) qRig = "all";`; !strings.Contains(body, want) {
		t.Errorf("the queue list no longer falls back to all stores when the chosen rig has no rows")
	}
}

// queueListFunc is the body of drawQueueList, the function that draws the
// whole queue inside the Work panel's folded list (gt-vcr3z). A test naming a
// function that is gone fails here rather than checking nothing.
func queueListFunc(t *testing.T) string {
	t.Helper()

	return pageFunc(t, "drawQueueList")
}

// TestWorkQueueEmptyDispatchableView reads the embedded page (gt-x9gk4): the
// pane's default view is empty whenever every ready bead is held or unshaped,
// so the message names the counts the operator would act on rather than
// reporting that no filter matched.
func TestWorkQueueEmptyDispatchableView(t *testing.T) {
	t.Parallel()

	body := queueListFunc(t)
	start := strings.Index(body, "if (!rows.length)")
	if start < 0 {
		t.Fatal("the queue list no longer branches on an empty row set")
	}
	body = body[start:]
	for _, want := range []string{
		`qTab === "ready" && qShape === "ok"`,
		"nothing is dispatchable right now",
		"beads need shaping",
		"beads are held",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the empty dispatchable view has no %q", want)
		}
	}
}

// TestEmptyDispatchableViewNamesClaimedBeadsApart draws the default view over a
// ready list of one bead needing shaping, two an agent has claimed and three a
// hold label keeps (gt-3spbos): the empty dispatchable view names the claimed
// beads apart from the held ones, and drops the held count when no bead is held.
func TestEmptyDispatchableViewNamesClaimedBeadsApart(t *testing.T) {
	t.Parallel()

	rows := []map[string]any{readyRow("gt-fix", "fix")}
	for _, id := range []string{"gt-claimed", "gt-claimed-two"} {
		b := readyRow(id, "held")
		b["assignee"] = "gastown/polecats/dag"
		rows = append(rows, b)
	}
	for _, label := range []string{"operator-only", "held", "needs-human"} {
		b := readyRow("gt-held-"+label, "held")
		b["labels"] = []string{label}
		rows = append(rows, b)
	}

	var empty string
	queueReadBack(t, drawQueuePage(t, queueRead(rows...)), "__qEmpty()", &empty)
	for _, want := range []string{"2 beads claimed by an agent", "3 beads are held"} {
		if !strings.Contains(empty, want) {
			t.Errorf("the empty dispatchable view reads %q, want it to name %q", empty, want)
		}
	}

	// The two claimed beads alone name no held count: the view drops the held
	// part instead of reading "0 beads are held".
	queueReadBack(t, drawQueuePage(t, queueRead(rows[:3]...)), "__qEmpty()", &empty)
	if strings.Contains(empty, "beads are held") {
		t.Errorf("the empty dispatchable view reads %q, want no held count with no held bead", empty)
	}
}

// TestWorkQueueMarksBeadsHeldByAnAssignee reads the embedded page (gt-j70o5):
// the dispatcher takes only unassigned beads, so a bead someone holds has to
// be told apart from free work — a tag on the row, a chip that filters to it —
// and the caption has to say which way the dispatcher reads an assignee.
func TestWorkQueueMarksBeadsHeldByAnAssignee(t *testing.T) {
	t.Parallel()

	page := string(indexHTML)
	for _, want := range []string{
		`else if (b.shape === "held")`,
		// The chip counts the held piece, so a bead a hold label keeps off the
		// dispatcher is counted beside the one an assignee holds (gt-bgumb7).
		`chip("held", inRig.filter(b => readyPiece(b) === "held").length`,
		"the spec dispatcher: shaped, unassigned",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html has no %q", want)
		}
	}
}

// TestStepWispRetireThePageNamesNoLeakedStepWisp reads the embedded page
// (gt-bpnyfb): there are no steps to leak, so the page carries no leaked step
// wisp line, split or chip.
func TestStepWispRetireThePageNamesNoLeakedStepWisp(t *testing.T) {
	t.Parallel()

	page := string(indexHTML)
	for _, gone := range []string{
		"leaked step wisp", "blocked_wisps", "blocked_work",
		"qWisp", "DEFAULT_QWISP", "isWisp", "wisps chip", "nothing is blocked outside",
	} {
		if strings.Contains(page, gone) {
			t.Errorf("index.html still names %q", gone)
		}
	}
}

// TestStepWispRetireTheBlockedTabListsARowTheServerMarkedWisp drives the
// Blocked tab over a reading that still carries the retired server verdict
// (gt-bpnyfb): the page no longer reads it, so the row is listed like any
// other blocked bead and a reintroduced filter would fail here.
func TestStepWispRetireTheBlockedTabListsARowTheServerMarkedWisp(t *testing.T) {
	t.Parallel()

	q := queueRead()
	q["blocked_total"] = 1
	q["blocked"] = []any{map[string]any{"id": "gt-wisp-4bac0", "title": "Self-review changes", "priority": 2, "rig": "gastown", "wisp": true}}
	dom := drawQueuePage(t, q)
	clickQueueChip(t, dom, "Blocked")
	if got := queueRowIDs(t, dom); !slices.Equal(got, []string{"gt-wisp-4bac0"}) {
		t.Errorf("the Blocked tab lists %q, want the row listed", got)
	}
}

// townRow is one ready bead of the town's own store, which the spec dispatcher
// never reads, shaped as the row would be if the lint had been run on it.
func townRow(id, shape string) map[string]any {
	return map[string]any{"id": id, "title": id + " work", "priority": 2, "rig": "hq", "shape": shape}
}

// workSummary is the Work panel's summary tiles, label → count, as the panel
// draws them: a count and the word it is counted under.
func workSummary(t *testing.T, dom *pageDOM) map[string]string {
	t.Helper()

	v, err := dom.vm.RunString(`JSON.stringify((() => {
		const out = {};
		const sum = __byId["beads"].children.__arr.find(c => String(c.className).split(" ").indexOf("wsum") >= 0);
		if (sum) for (const x of sum.children) out[String(x.children[1].textContent)] = String(x.children[0].textContent);
		return out;
	})())`)
	if err != nil {
		t.Fatalf("reading the panel's summary tiles: %v", err)
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		t.Fatalf("reading the panel's summary tiles: %v", err)
	}
	return out
}

// TestWorkTownStoreChip reads the drawn Work panel over a queue holding one
// gastown ready bead and two of the town store's (gt-50dkq): the spec
// dispatcher reads each rig's store and never the town's, so the town's beads
// are counted under a chip of their own, each row says the bead is not
// dispatched, and the ready-to-dispatch count and its row list leave them out.
func TestWorkTownStoreChip(t *testing.T) {
	t.Parallel()

	q := queueRead(readyRow("gt-rig1", "ok"), townRow("hq-town1", "ok"), townRow("hq-town2", "fix"))
	q["ready_rigs"] = map[string]any{"gastown": 1, "hq": 2}
	dom := drawQueuePage(t, q)

	chips := queueChips(t, dom)
	if got := chipNamed(t, chips, "ready to dispatch"); got.Count != "1" || !got.On {
		t.Errorf("the ready to dispatch chip reads %+v, want count 1 (the rig's bead) and open on a fresh page", got)
	}
	if got := chipNamed(t, chips, "town store, not dispatched"); got.Count != "2" || got.On {
		t.Errorf("the town store chip reads %+v, want count 2 and closed", got)
	}
	// The rig-stores count is the ready tab's own view of the list, so it reads
	// the rig stores' beads alone: the server's total covers the town store too
	// (gt-50dkq, gt-o14luy).
	if got := chipNamed(t, chips, "rig stores"); got.Count != "1" || !got.On {
		t.Errorf("the rig stores chip reads %+v, want count 1 (the rig's bead) and open on a fresh page", got)
	}
	if got := workSummary(t, dom)["start now"]; got != "1" {
		t.Errorf("the start now tile counts %q, want 1 (the rig's bead alone)", got)
	}
	if got := queueRowIDs(t, dom); !slices.Equal(got, []string{"gt-rig1"}) {
		t.Fatalf("the dispatchable view lists %q, want the rig's bead alone", got)
	}

	// The town store's chip lists every ready bead it holds, the unshaped one
	// included: no shape chip is offered there, since none of them is
	// dispatched.
	clickQueueChip(t, dom, "town store, not dispatched")
	if got := queueRowIDs(t, dom); !slices.Equal(got, []string{"hq-town1", "hq-town2"}) {
		t.Fatalf("the town store chip lists %q, want both of the town's beads", got)
	}
	for _, row := range queueRows(t, dom) {
		if !strings.Contains(row.Text, "not dispatched") {
			t.Errorf("the town store row reads %q, want it to say the bead is not dispatched", row.Text)
		}
	}

	// A town holding nothing but town-store beads used to read them all as
	// dispatchable. The view now names where they wait, and the chip that lists
	// them is drawn although the town store is the only store there is.
	dom = drawQueuePage(t, queueRead(townRow("hq-town1", "ok")))
	var empty string
	queueReadBack(t, dom, "__qEmpty()", &empty)
	if !strings.Contains(empty, "1 bead waits in the town store") {
		t.Errorf("the empty dispatchable view reads %q, want it to name the town store's waiting bead", empty)
	}
	if got := chipNamed(t, queueChips(t, dom), "town store, not dispatched"); got.Count != "1" {
		t.Errorf("a town whose only ready beads are its own store's draws %+v, want the town store chip with count 1", got)
	}
}

// TestWorkReadyCountRigsOnly reads the drawn Work panel back to the other half
// of gt-50dkq: leaving the town store out of the dispatch count leaves every
// rig's bead in it, the one the dispatcher's last tick passed over included.
func TestWorkReadyCountRigsOnly(t *testing.T) {
	t.Parallel()

	q := queueRead(readyRow("gt-rig1", "ok"), skippedRow("gt-rig2", "2026-10-29T11:58:00Z", "no seat: over the town total", 4), townRow("hq-town1", "ok"))
	q["ready_rigs"] = map[string]any{"gastown": 2, "hq": 1}
	dom := drawQueuePage(t, q)

	if got := chipNamed(t, queueChips(t, dom), "ready to dispatch"); got.Count != "2" {
		t.Errorf("the ready to dispatch chip counts %q, want 2: the rig's shaped bead and the one its tick passed over", got.Count)
	}
	// The start-now piece counts the shaped beads of the rig stores, as the
	// dispatchable tile it replaced did.
	if got := workSummary(t, dom)["start now"]; got != "1" {
		t.Errorf("the start now tile counts %q, want 1 (the rig's shaped bead)", got)
	}
	// The rows are the two rig beads and nothing else: the town store's bead is
	// under its own chip, and the one the tick passed over is still here
	// (gt-50dkq).
	if got := queueRowIDs(t, dom); !slices.Equal(got, []string{"gt-rig1", "gt-rig2"}) {
		t.Errorf("the dispatchable view lists %q, want exactly the rig's two beads", got)
	}
}

// TestWorkReadyOverflowCountsOnlyDispatchable reads the line the ready list
// draws when the server sent fewer rows than it counted (gt-50dkq). The count
// behind "+N more" is the same total the all-stores chip reads, so the town
// store's beads are not in it: they are listed under their own chip, and
// counting them here would say rows the view cannot show are missing from it.
func TestWorkReadyOverflowCountsOnlyDispatchable(t *testing.T) {
	t.Parallel()

	q := queueRead(readyRow("gt-rig1", "ok"), townRow("hq-town1", "ok"), townRow("hq-town2", "fix"))
	// The server capped the rows it sent: 48 beads in the rig stores, 2 in the
	// town store, of which 1 and 2 rows arrived.
	q["ready_total"] = 50
	q["ready_rigs"] = map[string]any{"gastown": 48, "hq": 2}
	dom := drawQueuePage(t, q)

	clickQueueChip(t, dom, "ready to dispatch") // the shape filter off: every rig row shows
	if got, want := queueOverflow(t, dom), "+47 more"; !strings.HasPrefix(got, want) {
		t.Errorf("the ready list overflows with %q, want %q (48 dispatchable beads less the 1 shown, not 50 less 1)", got, want)
	}
}
