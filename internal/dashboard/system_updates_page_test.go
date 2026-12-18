package dashboard

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The System updates pane draws the feed's joined section: one row per landed
// commit, newest first, a chip per pipeline stage. The feed hands the rows over
// joined and sorted (system_updates.go), so these tests drive the page's own
// render function and read back what it drew.

// systemUpdatesSources is the section's account of which source behind the rows
// could not be read: the whole join, the roll's own record, the sweep, or the
// pipeline read that held no earlier run.
type systemUpdatesSources struct {
	unavailable  bool
	rollUnknown  bool
	sweepUnknown bool
	runsUnknown  bool
}

func systemUpdatesState(src systemUpdatesSources, rows ...any) map[string]any {
	su := map[string]any{"rows": rows}
	if src.unavailable {
		su["unavailable"] = true
	}
	if src.rollUnknown {
		su["roll_unknown"] = true
	}
	if src.sweepUnknown {
		su["sweep_unknown"] = true
	}
	if src.runsUnknown {
		su["runs_unknown"] = true
	}
	return map[string]any{"system_updates": su}
}

func systemUpdateStage(tier, verdict string) map[string]any {
	return map[string]any{"tier": tier, "verdict": verdict}
}

func systemUpdateRun(workflow, status string) map[string]any {
	return map[string]any{"workflow": workflow, "status": status}
}

// systemUpdateGoodRow is one commit every stage of the pipeline passed, so a test
// can break one stage and read the chip it changed.
func systemUpdateGoodRow() map[string]any {
	return map[string]any{
		"sha":   "abcdef123456",
		"sweep": map[string]any{"stages": []any{systemUpdateStage("shell", "GREEN"), systemUpdateStage("integration", "GREEN"), systemUpdateStage("race", "GREEN")}},
		"runs":  []any{systemUpdateRun("post-land.yml", "success"), systemUpdateRun("images.yml", "success")},
		"roll":  map[string]any{"outcome": "ok"},
	}
}

// systemUpdateRowText is one row's six stage chips as "stage=colour", in draw
// order. The pair chip between images and roll is the seventh and is read by
// the pair tests, not here.
func systemUpdateRowText(t *testing.T, dom *pageDOM, row int) string {
	t.Helper()
	var out []string
	for i := 1; i <= 7; i++ {
		chip := dom.descend(t, "systemupdates", row, i)
		if strings.HasPrefix(chip.Text, "pair ") {
			continue
		}
		out = append(out, strings.Fields(chip.Text)[0]+"="+strings.TrimPrefix(chip.Class, "tag "))
	}
	return strings.Join(out, " ")
}

// One row per commit, newest first, six stage chips in pipeline order, coloured
// green for a pass, red for a failure, amber while it runs, grey for a stage the
// commit never reached.
func TestSystemUpdatesPageDrawsAStageChipRowPerCommit(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	dom.call(t, "renderSystemUpdates", systemUpdatesState(systemUpdatesSources{},
		map[string]any{
			"sha":   "abcdef123456",
			"sweep": map[string]any{"stages": []any{systemUpdateStage("shell", "GREEN"), systemUpdateStage("integration", "RED"), systemUpdateStage("race", "GREEN")}},
			"runs":  []any{systemUpdateRun("post-land.yml", "running"), systemUpdateRun("images.yml", "success")},
			"roll":  map[string]any{"outcome": "ok"},
		},
		map[string]any{
			"sha":   "123456789abc",
			"sweep": map[string]any{"stages": []any{systemUpdateStage("shell", "GREEN")}},
			"runs":  []any{systemUpdateRun("post-land.yml", "success"), systemUpdateRun("images.yml", "failure")},
		}))
	if got := dom.element(t, "systemupdates").Kids; got != 2 {
		t.Fatalf("the pane drew %d rows, want one per commit", got)
	}
	for row, want := range []string{
		"post-land=warnc shell=good integration=badc race=good images=good roll=good",
		"post-land=good shell=good integration=absent race=absent images=badc roll=absent",
	} {
		if got := systemUpdateRowText(t, dom, row); got != want {
			t.Errorf("row %d reads %q, want %q", row, got, want)
		}
	}
	for row, sha := range []string{"abcdef123456", "123456789abc"} {
		if got := dom.descend(t, "systemupdates", row, 0).Text; got != sha {
			t.Errorf("row %d names %q, want the feed's %q", row, got, sha)
		}
	}
}

// A stage missing while a source behind the section could not be read is
// unknown, not absent: the run may have happened and its record been lost.
func TestSystemUpdatesPageDrawsAnUnreadableSourceAsUnknown(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		unavailable bool
		cls, word   string
	}{{false, "absent", "not run"}, {true, "warnc", "not read"}} {
		dom := newPageDOM(t)
		dom.call(t, "renderSystemUpdates", systemUpdatesState(systemUpdatesSources{unavailable: tc.unavailable}, map[string]any{"sha": "abcdef123456"}))
		for i := 1; i <= 7; i++ {
			chip := dom.descend(t, "systemupdates", 0, i)
			if strings.HasPrefix(chip.Text, "pair ") {
				continue
			}
			if !strings.Contains(" "+chip.Class+" ", " "+tc.cls+" ") || !strings.Contains(chip.Title, tc.word) {
				t.Errorf("unavailable=%v chip %d wears %q titled %q, want %q and %q", tc.unavailable, i, chip.Class, chip.Title, tc.cls, tc.word)
			}
		}
	}
}

// An unreadable roll, sweep or pipeline-run source marks its own stages
// unknown, not absent, without touching the other sources': the section's
// whole-join flag is not the only signal that a record was lost.
func TestSystemUpdatesPageDrawsAnUnreadableRecordSourceAsUnknown(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		src  systemUpdatesSources
		want string
	}{
		{"roll source", systemUpdatesSources{rollUnknown: true},
			"post-land=absent shell=absent integration=absent race=absent images=absent roll=warnc"},
		{"sweep source", systemUpdatesSources{sweepUnknown: true},
			"post-land=absent shell=warnc integration=warnc race=warnc images=absent roll=absent"},
		{"run source", systemUpdatesSources{runsUnknown: true},
			"post-land=warnc shell=absent integration=absent race=absent images=warnc roll=absent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dom := newPageDOM(t)
			dom.call(t, "renderSystemUpdates", systemUpdatesState(tc.src, map[string]any{"sha": "abcdef123456"}))
			if got := systemUpdateRowText(t, dom, 0); got != tc.want {
				t.Errorf("%s: row reads %q, want %q", tc.name, got, tc.want)
			}
			for _, i := range []int{1, 2, 3, 4, 5, 7} {
				chip := dom.descend(t, "systemupdates", 0, i)
				if strings.Contains(chip.Class, "warnc") && !strings.Contains(chip.Title, "not read") {
					t.Errorf("%s: chip %d is unknown but titled %q, want a lost source", tc.name, i, chip.Title)
				}
			}
		})
	}
}

// A status, verdict or outcome the pane does not recognise is failed, never
// passed: an unknown reading is not a clean one.
func TestSystemUpdatesPageDrawsAnUnknownStatusAsFailed(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		row  func() map[string]any
		chip int
		want string
	}{
		{"run status", func() map[string]any {
			r := systemUpdateGoodRow()
			r["runs"] = []any{systemUpdateRun("post-land.yml", "mystery"), systemUpdateRun("images.yml", "success")}
			return r
		}, 0, "post-land=badc"},
		{"sweep verdict", func() map[string]any {
			r := systemUpdateGoodRow()
			r["sweep"] = map[string]any{"stages": []any{systemUpdateStage("shell", "MURKY"), systemUpdateStage("integration", "GREEN"), systemUpdateStage("race", "GREEN")}}
			return r
		}, 1, "shell=badc"},
		{"roll outcome", func() map[string]any {
			r := systemUpdateGoodRow()
			r["roll"] = map[string]any{"outcome": "mystery"}
			return r
		}, 5, "roll=badc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dom := newPageDOM(t)
			dom.call(t, "renderSystemUpdates", systemUpdatesState(systemUpdatesSources{}, tc.row()))
			if got := strings.Split(systemUpdateRowText(t, dom, 0), " ")[tc.chip]; got != tc.want {
				t.Errorf("%s: chip reads %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

// The pane says which of the two empty states it is in — no read yet versus a
// read with no landed commits — and counts the rows it drew.
func TestSystemUpdatesPageDrawsTheEmptyStateAndCountNote(t *testing.T) {
	t.Parallel()

	unread := newPageDOM(t)
	unread.call(t, "renderSystemUpdates", map[string]any{})
	if got := unread.element(t, "systemupdates").Kids; got != 1 {
		t.Fatalf("no section drew %d lines, want the reading placeholder", got)
	}
	if got := unread.descend(t, "systemupdates", 0).Text; got != "reading the system updates…" {
		t.Errorf("no section reads %q, want the reading placeholder", got)
	}
	if got := unread.element(t, "systemupdatesnote").Text; got != "" {
		t.Errorf("no section shows the note %q, want none", got)
	}

	empty := newPageDOM(t)
	empty.call(t, "renderSystemUpdates", systemUpdatesState(systemUpdatesSources{}))
	if got := empty.descend(t, "systemupdates", 0).Text; got != "no landed commits yet" {
		t.Errorf("an empty read says %q, want no landed commits", got)
	}

	for _, tc := range []struct {
		rows int
		want string
	}{{1, "1 commit"}, {2, "2 commits"}} {
		dom := newPageDOM(t)
		rows := make([]any, tc.rows)
		for i := range rows {
			rows[i] = map[string]any{"sha": "abcdef123456"}
		}
		dom.call(t, "renderSystemUpdates", systemUpdatesState(systemUpdatesSources{}, rows...))
		if got := dom.element(t, "systemupdatesnote").Text; got != tc.want {
			t.Errorf("%d rows show the note %q, want %q", tc.rows, got, tc.want)
		}
	}
}

// The header says what the pane holds: the rows it drew, and when the row cap
// cut commits, how many older ones are not shown. The count is of commits the
// join knows, so it reads "older not shown", never "undeployed" (gt-3bhxmy).
func TestSystemUpdatesPageDrawsTheCutCount(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		rows int
		more int
		set  bool
		want string
	}{
		{name: "three cut", rows: 6, more: 3, set: true, want: "6 commits · 3 older not shown"},
		{name: "one older not shown", rows: 1, more: 1, set: true, want: "1 commit · 1 older not shown"},
		{name: "nothing cut", rows: 6, more: 0, set: true, want: "6 commits"},
		{name: "more absent", rows: 6, want: "6 commits"},
		{name: "one row", rows: 1, want: "1 commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows := make([]any, tc.rows)
			for i := range rows {
				rows[i] = map[string]any{"sha": "abcdef123456"}
			}
			state := systemUpdatesState(systemUpdatesSources{}, rows...)
			if tc.set {
				state["system_updates"].(map[string]any)["more"] = tc.more
			}
			dom := newPageDOM(t)
			dom.call(t, "renderSystemUpdates", state)
			if got := dom.element(t, "systemupdatesnote").Text; got != tc.want {
				t.Errorf("%s: the header reads %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

// The pane is a fold in the left column, directly above Cost (beadsPageColumns
// pins the column order; gt-jhhg6y). The page's push table points the section
// at the pane, and its redraw draws it.
func TestSystemUpdatesPageIsALeftColumnFold(t *testing.T) {
	t.Parallel()

	left, right := pageColumnKeys(t)
	if !slices.Contains(left, "systemupdates") {
		t.Errorf("the left column holds %v, with no System updates pane", left)
	}
	if slices.Contains(right, "systemupdates") {
		t.Error("the System updates pane is also in the right column")
	}

	dom := newPageDOM(t)
	if got := pageExpr(t, dom, `PANES.systemupdates.sec + "|" + PANES.systemupdates.body.join(",")`); got != "systemupdates|systemupdates" {
		t.Errorf("the push table points %q, want the systemupdates section and body", got)
	}
	raw, err := json.Marshal(systemUpdatesState(systemUpdatesSources{}, map[string]any{"sha": "abcdef123456"}))
	if err != nil {
		t.Fatalf("encoding the reading: %v", err)
	}
	// The section folds like the rest of the grid, so a reader opens it before
	// the redraw draws it, the way it starts closed on a fresh load.
	dom.press(t, "systemupdates", "click")
	if _, err := dom.vm.RunString("state = " + string(raw) + "; renderAll();"); err != nil {
		t.Fatalf("drawing the reading: %v", err)
	}
	if got := dom.element(t, "systemupdates").Kids; got != 1 {
		t.Errorf("the redraw drew %d rows, want the one row of the reading", got)
	}
}

// systemUpdateRowLeaf reads back a row's leaf whose text names the given stage,
// so a test is not tied to where the row's own time sits among the chips.
func systemUpdateRowLeaf(t *testing.T, dom *pageDOM, row int, stage string) drawn {
	t.Helper()

	n := dom.descend(t, "systemupdates", row).Kids
	for i := 0; i < n; i++ {
		leaf := dom.descend(t, "systemupdates", row, i)
		if strings.HasPrefix(leaf.Text, stage+" ") {
			return leaf
		}
	}
	t.Fatalf("row %d draws no %s chip", row, stage)
	return drawn{}
}

// Each row draws when it last changed right after its sha — the viewer's own
// 24-hour clock, with the feed's full stamp and its age in the title — and every
// stage chip's title names that stage's own time, not the row's, so a row whose
// order looks wrong can be read against the times its stages reported
// (gt-okg1kq).
func TestSystemUpdatesPageDrawsEachRowsTime(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	const (
		rowAt     = "2026-11-24T18:50:00Z"
		sweepAt   = "2026-11-24T18:47:00Z"
		postLand  = "2026-11-24T18:44:00Z"
		imagesEnd = "2026-11-24T18:49:00Z"
		rollEnd   = "2026-11-24T18:50:00Z"
	)
	dom.call(t, "renderSystemUpdates", systemUpdatesState(systemUpdatesSources{},
		map[string]any{
			"sha":   "ee9028c0c814",
			"at":    rowAt,
			"sweep": map[string]any{"at": sweepAt, "stages": []any{systemUpdateStage("shell", "GREEN"), systemUpdateStage("integration", "GREEN"), systemUpdateStage("race", "GREEN")}},
			"runs": []any{
				map[string]any{"workflow": "post-land.yml", "status": "success", "started": "2026-11-24T18:43:00Z", "ended": postLand},
				map[string]any{"workflow": "images.yml", "status": "success", "started": "2026-11-24T18:48:00Z", "ended": imagesEnd},
			},
			"roll": map[string]any{"outcome": "ok", "started_at": "2026-11-24T18:48:30Z", "ended_at": rollEnd},
		}))

	// The row is the sha, its time, the six stage chips and the pair chip.
	row := dom.descend(t, "systemupdates", 0)
	if row.Kids != 9 {
		t.Fatalf("the row drew %d children, want the sha, its time, six stage chips and the pair chip", row.Kids)
	}
	at := dom.descend(t, "systemupdates", 0, 1)
	wantClock := pageExpr(t, dom, "clock("+quoteJS(rowAt)+").slice(0, 5)")
	if at.Text != wantClock {
		t.Errorf("the row's time reads %q, want the viewer's local %q", at.Text, wantClock)
	}
	if !strings.Contains(at.Title, rowAt) {
		t.Errorf("the row's time is titled %q, want the feed's full stamp %q in it", at.Title, rowAt)
	}
	if wantAge := pageExpr(t, dom, "age("+quoteJS(rowAt)+")"); !strings.Contains(at.Title, wantAge+" ago") {
		t.Errorf("the row's time is titled %q, want how long ago it changed (%q) in it", at.Title, wantAge+" ago")
	}

	for stage, want := range map[string]string{
		"post-land":   postLand,
		"shell":       sweepAt,
		"integration": sweepAt,
		"race":        sweepAt,
		"images":      imagesEnd,
		"roll":        rollEnd,
	} {
		chip := systemUpdateRowLeaf(t, dom, 0, stage)
		if !strings.Contains(chip.Title, want) {
			t.Errorf("the %s chip is titled %q, want that stage's own time %q in it", stage, chip.Title, want)
		}
	}
}

// A time the feed uses for "not yet" draws nothing: a running run reports the
// epoch as its end, so its chip names when it started and never 1970, and a row
// whose at is the zero time or missing draws no time at all (gt-okg1kq).
func TestSystemUpdatesPageDrawsNoEpochTime(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	const started = "2026-11-24T18:44:00Z"
	dom.call(t, "renderSystemUpdates", systemUpdatesState(systemUpdatesSources{},
		map[string]any{
			"sha":  "ee9028c0c814",
			"runs": []any{map[string]any{"workflow": "post-land.yml", "status": "running", "started": started, "ended": "1970-01-01T00:00:00Z"}},
		},
		map[string]any{"sha": "aaaaaaaaaaaa", "at": "0001-01-01T00:00:00Z"},
		map[string]any{"sha": "123456789abc"}))

	chip := systemUpdateRowLeaf(t, dom, 0, "post-land")
	if !strings.Contains(chip.Title, started) {
		t.Errorf("row 0: the post-land chip is titled %q, want the running run's start %q in it", chip.Title, started)
	}
	n := dom.descend(t, "systemupdates", 0).Kids
	for i := 0; i < n; i++ {
		leaf := dom.descend(t, "systemupdates", 0, i)
		if strings.Contains(leaf.Text, "1970") || strings.Contains(leaf.Title, "1970") {
			t.Errorf("row 0: leaf %d reads %q titled %q, want the epoch time never drawn", i, leaf.Text, leaf.Title)
		}
	}
	// Rows 1 and 2 carry the zero time and no at, so their first chip follows
	// their sha directly and no leaf names year 1.
	for _, row := range []int{1, 2} {
		if second := dom.descend(t, "systemupdates", row, 1); !strings.HasPrefix(second.Text, "post-land ") {
			t.Errorf("row %d has no real at, so its first chip should follow its sha; leaf 1 reads %q", row, second.Text)
		}
		for i := 0; i < dom.descend(t, "systemupdates", row).Kids; i++ {
			leaf := dom.descend(t, "systemupdates", row, i)
			if strings.Contains(leaf.Text, "0001") || strings.Contains(leaf.Title, "0001") {
				t.Errorf("row %d: leaf %d reads %q titled %q, want the zero time never drawn", row, i, leaf.Text, leaf.Title)
			}
		}
	}
}

// A stage the row holds no record for names no time, and a sweep's at belongs
// only to the tiers that sweep recorded: a chip for a stage that never ran is
// not dated by another stage's clock (gt-okg1kq).
func TestSystemUpdatesPageDrawsNoTimeForAStageWithoutARecord(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	const sweepAt = "2026-11-24T18:47:00Z"
	dom.call(t, "renderSystemUpdates", systemUpdatesState(systemUpdatesSources{},
		map[string]any{
			"sha":   "ee9028c0c814",
			"sweep": map[string]any{"at": sweepAt, "stages": []any{systemUpdateStage("shell", "GREEN")}},
		}))

	if chip := systemUpdateRowLeaf(t, dom, 0, "shell"); !strings.Contains(chip.Title, sweepAt) {
		t.Errorf("the shell chip is titled %q, want the sweep's time %q in it", chip.Title, sweepAt)
	}
	for _, stage := range []string{"integration", "race", "post-land", "images", "roll"} {
		chip := systemUpdateRowLeaf(t, dom, 0, stage)
		if strings.Contains(chip.Title, sweepAt) || strings.Contains(chip.Title, " ago") {
			t.Errorf("the %s chip is titled %q, want no time for a stage the row holds no record of", stage, chip.Title)
		}
	}
}

// sweepTableSweep is one sweep of the section's Sweeps list, off the feed's
// TierSweepRow: its time, its commit and, where the record kept one, its total.
func sweepTableSweep(at, sha string, secs any) map[string]any {
	row := map[string]any{"at": at, "sha": sha}
	if secs != nil {
		row["secs"] = secs
	}
	return row
}

// sweepTableState is a reading carrying the section's sweeps above its one
// commit row; a nil list leaves the key out, as a feed that predates it does.
func sweepTableState(src systemUpdatesSources, sweeps []any) map[string]any {
	st := systemUpdatesState(src, systemUpdateGoodRow())
	if sweeps != nil {
		st["system_updates"].(map[string]any)["sweeps"] = sweeps
	}
	return st
}

// sweepTableSweeps is five sweeps, newest first, each breaking something the
// table draws: one from today, a lost total, an empty sha, a stamp that is not
// a time, and a sha the table has to cut.
func sweepTableSweeps(today string) []any {
	return []any{
		sweepTableSweep(today, "aaaa111122223333444455556666777788889999", 1830),
		sweepTableSweep("2020-03-04T18:05:00Z", "bbbb2222333344445555", nil),
		sweepTableSweep("2020-03-04T12:00:00Z", "", 95),
		sweepTableSweep("0001-01-01T00:00:00Z", "dddd444455556666", 7200),
		sweepTableSweep("2020-01-01T23:00:00Z", "eeee55556666", 60),
	}
}

// sweepTableLine reads back one line of the pane's sweeps table, line 0 being
// its header, as each cell's text, class and title.
func sweepTableLine(t *testing.T, dom *pageDOM, line int) []drawn {
	t.Helper()

	n := dom.descend(t, "systemupdates", 0, line).Kids
	cells := make([]drawn, n)
	for i := range cells {
		cells[i] = dom.descend(t, "systemupdates", 0, line, i)
	}
	return cells
}

// renderSystemUpdatesAt draws the pane at a fixed clock: the when cells are
// dated against the clock the render is handed rather than the wall clock, so a
// test pins the day boundary (gt-h698cz).
func renderSystemUpdatesAt(t *testing.T, dom *pageDOM, now time.Time, state map[string]any) {
	t.Helper()

	js, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encoding the reading: %v", err)
	}
	if _, err := dom.vm.RunString("renderSystemUpdates(" + string(js) + ", " + strconv.FormatInt(now.UnixMilli(), 10) + ")"); err != nil {
		t.Fatalf("drawing the pane at the fixed clock: %v", err)
	}
}

// The when cell dates its sweep against the clock the render is handed, not the
// wall clock, so a row drawn on its own day is from today even when the run
// starts at any moment: the test pins both sides of a local midnight. Read just
// before that midnight the row is today and draws only its time; read just
// after it, the same row keeps the day it was drawn for (gt-h698cz).
func TestSystemUpdatesWhenCellToday(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	midnight := time.Date(2026, 1, 16, 0, 0, 0, 0, time.Local)
	before, after := midnight.Add(-30*time.Second), midnight.Add(30*time.Second)
	stamp := before.UTC().Format(time.RFC3339)
	clockOnly := pageExpr(t, dom, `clock("`+stamp+`").slice(0, 5)`)
	dated := pageExpr(t, dom, `new Date("`+stamp+`").toLocaleDateString([], {month: "short", day: "numeric"}) + " " + clock("`+stamp+`").slice(0, 5)`)
	state := sweepTableState(systemUpdatesSources{}, []any{sweepTableSweep(stamp, "aaaa11112222", 60)})
	for _, tc := range []struct {
		name string
		now  time.Time
		want string
	}{
		{"read just before local midnight", before, clockOnly},
		{"read just after local midnight", after, dated},
	} {
		renderSystemUpdatesAt(t, dom, tc.now, state)
		if got := sweepTableLine(t, dom, 1)[0].Text; got != tc.want {
			t.Errorf("%s: the when cell reads %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The pane draws the section's sweeps as a table under the sweep block and
// above its commit rows (gt-8a819i): one line per sweep, newest first, with the
// when, the commit, the three tier verdicts and the total, and a dash for a
// total the record lost.
func TestSystemUpdatesSweepTable(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	// The fixture's today sweep and the clock the pane draws at are the same
	// fixed instant, so the row is from today whatever day the run happens on and
	// the expectation cannot straddle local midnight (gt-h698cz).
	today := "2026-03-04T09:12:00Z"
	now, err := time.Parse(time.RFC3339, today)
	if err != nil {
		t.Fatalf("the fixture's today stamp: %v", err)
	}
	renderSystemUpdatesAt(t, dom, now, sweepTableState(systemUpdatesSources{}, sweepTableSweeps(today)))

	if got := dom.element(t, "systemupdates").Kids; got != 2 {
		t.Fatalf("the pane drew %d lines, want the table and the one commit row", got)
	}
	if got := dom.descend(t, "systemupdates", 0).Kids; got != 6 {
		t.Fatalf("the table drew %d lines, want a header and one per sweep", got)
	}
	for i, want := range []string{"When", "Commit", "Shell", "Integration", "Race", "Total"} {
		if got := dom.descend(t, "systemupdates", 0, 0, i).Text; got != want {
			t.Errorf("header cell %d reads %q, want %q", i, got, want)
		}
	}
	if got := dom.descend(t, "systemupdates", 0, 0, 5).Class; got != "n" {
		t.Errorf("the Total header wears %q, want the right-aligned column class", got)
	}

	// A when-cell is the sweep's time on the viewer's clock, with the date unless
	// the sweep is from today. The expected text is built from the page's own
	// clock, not from the function under test, so it holds in any zone.
	clockOf := func(iso string) string { return pageExpr(t, dom, `clock("`+iso+`").slice(0, 5)`) }
	dated := func(iso string) string {
		return pageExpr(t, dom, `new Date("`+iso+`").toLocaleDateString([], {month: "short", day: "numeric"})`) + " " + clockOf(iso)
	}
	// The stamps are the fixture's own. Line 3's is not a real time, so it draws a
	// dash and has no title; the first sweep is dated against the fixed clock
	// above, so it reads as today wherever the run starts.
	var stamps []string
	for _, row := range sweepTableSweeps(today) {
		stamps = append(stamps, row.(map[string]any)["at"].(string))
	}
	whens := []string{clockOf(today), dated(stamps[1]), dated(stamps[2]), "–", dated(stamps[4])}
	for line, want := range []struct{ sha, total string }{
		{"aaaa11112222", "31m"},
		{"bbbb22223333", "–"},
		{"–", "2m"},
		{"dddd44445555", "2h00m"},
		{"eeee55556666", "60s"},
	} {
		cells := sweepTableLine(t, dom, line+1)
		if len(cells) != 6 {
			t.Fatalf("sweep line %d drew %d cells, want six", line, len(cells))
		}
		if cells[0].Text != whens[line] {
			t.Errorf("sweep line %d reads the when %q, want %q", line, cells[0].Text, whens[line])
		}
		if line != 3 && !strings.Contains(cells[0].Title, stamps[line]) {
			t.Errorf("sweep line %d's when is titled %q, want the feed's stamp %q in it", line, cells[0].Title, stamps[line])
		}
		if cells[1].Text != want.sha || cells[5].Text != want.total || cells[5].Class != "n" {
			t.Errorf("sweep line %d reads the commit %q and total %q wearing %q, want %q and %q wearing n", line, cells[1].Text, cells[5].Text, cells[5].Class, want.sha, want.total)
		}
	}
	// The full sha is kept in the commit cell's title, where the cut one hides it.
	if got := sweepTableLine(t, dom, 1)[1].Title; got != "aaaa111122223333444455556666777788889999" {
		t.Errorf("the commit cell is titled %q, want the sweep's full sha", got)
	}
	if got := dom.descend(t, "systemupdates", 1).Kids; got != 8 {
		t.Errorf("the commit row under the table drew %d children, want its sha, six chips and the pair chip", got)
	}
}

// A reading with no sweeps draws no table, and neither does an unread sweep
// source: an unread section is not one that says there were none (gt-8a819i).
func TestSystemUpdatesSweepTableDrawsNothing(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		src    systemUpdatesSources
		sweeps []any
	}{
		{"a feed that carries no list", systemUpdatesSources{}, nil},
		{"an empty list", systemUpdatesSources{}, []any{}},
		{"a sweep source that could not be read", systemUpdatesSources{sweepUnknown: true}, sweepTableSweeps("2020-03-05T21:40:00Z")},
		{"an unavailable section", systemUpdatesSources{unavailable: true}, sweepTableSweeps("2020-03-05T21:40:00Z")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dom := newPageDOM(t)
			dom.call(t, "renderSystemUpdates", sweepTableState(tc.src, tc.sweeps))
			if got := dom.element(t, "systemupdates").Kids; got != 1 {
				t.Fatalf("the pane drew %d lines, want the one commit row and no table", got)
			}
			if got := dom.descend(t, "systemupdates", 0).Kids; got != 8 {
				t.Errorf("the pane's only line drew %d children, want a commit row rather than a table", got)
			}
		})
	}
}

// sweepFailedStage is one stage of a sweep in the failed-packages tests: its tier
// and verdict as the feed sends them, and its failed package names when the feed
// carries them. A nil failed leaves the key out, as the feed does for a stage
// that names none.
func sweepFailedStage(tier, verdict string, failed any) map[string]any {
	st := systemUpdateStage(tier, verdict)
	if failed != nil {
		st["failed"] = failed
	}
	return st
}

// A RED sweep that carries failed packages draws their names on one line under
// the sweeps table and above the commit rows (gt-2y5tti): the sweep's commit,
// then each tier's failed packages.
func TestSystemUpdatesRedPackagesDrawTheNames(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	dom.call(t, "renderSystemUpdates", sweepTableState(systemUpdatesSources{}, []any{
		sweepVerdictSweep("2020-03-05T21:40:00Z",
			sweepFailedStage("shell", "GREEN", nil),
			sweepFailedStage("integration", "RED", []any{"pkg/alpha", "pkg/beta"})),
	}))

	if got := dom.element(t, "systemupdates").Kids; got != 3 {
		t.Fatalf("the pane drew %d lines, want the table, the failed line and the commit row", got)
	}
	line := dom.descend(t, "systemupdates", 1)
	for _, name := range []string{"pkg/alpha", "pkg/beta"} {
		if !strings.Contains(line.Text, name) {
			t.Errorf("the failed line reads %q, want it to name %s", line.Text, name)
		}
	}
}

// A sweep draws no failed line unless it is RED and names a package: a RED sweep
// the feed sends no names for, a names list that is empty or blank or not a list,
// a GREEN sweep that carries names, and an unread sweep source all draw none
// (gt-2y5tti). The pane keeps the table and the commit row, or the commit row alone
// when the sweep source is unread.
func TestSystemUpdatesRedPackagesDrawNoLine(t *testing.T) {
	t.Parallel()

	red := func(failed any) []any {
		return []any{sweepVerdictSweep("2020-03-05T21:40:00Z", sweepFailedStage("race", "RED", failed))}
	}
	for _, tc := range []struct {
		name   string
		src    systemUpdatesSources
		sweeps []any
		kids   int
	}{
		{"a RED sweep the feed sends no names for", systemUpdatesSources{}, red(nil), 2},
		{"a RED sweep with an empty names list", systemUpdatesSources{}, red([]any{}), 2},
		{"a RED sweep whose names are all blank", systemUpdatesSources{}, red([]any{" ", ""}), 2},
		{"a RED sweep whose names are not a list", systemUpdatesSources{}, red("pkg/alpha"), 2},
		{"a GREEN sweep that carries names", systemUpdatesSources{}, []any{
			sweepVerdictSweep("2020-03-05T21:40:00Z", sweepFailedStage("race", "GREEN", []any{"pkg/alpha"})),
		}, 2},
		{"a sweep source that could not be read", systemUpdatesSources{sweepUnknown: true}, red([]any{"pkg/alpha"}), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dom := newPageDOM(t)
			dom.call(t, "renderSystemUpdates", sweepTableState(tc.src, tc.sweeps))
			if got := dom.element(t, "systemupdates").Kids; got != tc.kids {
				t.Fatalf("the pane drew %d lines, want %d and no failed line", got, tc.kids)
			}
		})
	}
}

// sweepVerdictSweep is one sweep of the verdict test: its stages as the feed
// sends them, and no stages key for a sweep whose record kept none.
func sweepVerdictSweep(at string, stages ...any) map[string]any {
	row := map[string]any{"at": at, "sha": "aa11bb22cc33"}
	if stages != nil {
		row["stages"] = stages
	}
	return row
}

// The sweeps table draws each sweep's shell, integration and race verdict
// (gt-uccxvv): the word the sweep recorded, and a dash for a tier it did not
// run and for a stage that carries no verdict — never a question mark. A
// stage for a tier the table has no column for is not drawn as one.
func TestSystemUpdatesSweepVerdicts(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	dom.call(t, "renderSystemUpdates", sweepTableState(systemUpdatesSources{}, []any{
		sweepVerdictSweep("2020-03-05T21:40:00Z",
			systemUpdateStage("shell", "GREEN"),
			systemUpdateStage("integration", "GREEN"),
			systemUpdateStage("race", "GREEN")),
		sweepVerdictSweep("2020-03-05T21:30:00Z",
			systemUpdateStage("shell", "GREEN"),
			systemUpdateStage("integration", "RED")),
		sweepVerdictSweep("2020-03-05T21:20:00Z",
			map[string]any{"tier": "shell"},
			map[string]any{"tier": "integration", "verdict": ""},
			map[string]any{"tier": "race", "verdict": "  "}),
		sweepVerdictSweep("2020-03-05T21:10:00Z"),
		sweepVerdictSweep("2020-03-05T21:00:00Z", systemUpdateStage("e2e", "RED")),
	}))

	for i, want := range []string{"When", "Commit", "Shell", "Integration", "Race", "Total"} {
		if got := dom.descend(t, "systemupdates", 0, 0, i).Text; got != want {
			t.Errorf("header cell %d reads %q, want %q", i, got, want)
		}
	}
	tiers := []string{"shell", "integration", "race"}
	for line, want := range [][3]string{
		{"GREEN", "GREEN", "GREEN"},
		{"GREEN", "RED", "–"},
		{"–", "–", "–"},
		{"–", "–", "–"},
		{"–", "–", "–"},
	} {
		cells := sweepTableLine(t, dom, line+1)
		if len(cells) != 6 {
			t.Fatalf("sweep line %d drew %d cells, want six", line, len(cells))
		}
		for col, tier := range tiers {
			if got := cells[col+2].Text; got != want[col] {
				t.Errorf("sweep line %d's %s cell reads %q, want %q", line, tier, got, want[col])
			}
		}
	}
}

// systemUpdateRunWithSteps is an update run that has ended with the given steps.
func systemUpdateRunWithSteps(outcome string, steps ...any) map[string]any {
	return map[string]any{"running": false, "run_id": "run-7", "source": "daemon", "outcome": outcome, "elapsed_sec": 600, "steps": steps}
}

// An ok update whose verify step says the render drift check could not read the
// cluster, or found it differing, draws one warning line above the commit rows
// with that detail as its text. Any other run draws none, and a changed run
// redraws the pane.
func TestSystemUpdatesShowsRenderDrift(t *testing.T) {
	t.Parallel()

	row := map[string]any{"sha": "abcdef123456"}
	reading := func(update map[string]any) map[string]any {
		s := systemUpdatesState(systemUpdatesSources{}, row)
		if update != nil {
			s["update"] = update
		}
		return s
	}

	for _, detail := range []string{"render drift: unreadable", "render differs: 3 objects (gt town cluster plan, then a deployer apply)"} {
		t.Run("an ok run draws its verify detail: "+detail, func(t *testing.T) {
			t.Parallel()

			dom := newPageDOM(t)
			dom.call(t, "renderSystemUpdates", reading(systemUpdateRunWithSteps("ok", updateStep("verify", "ok", detail))))
			line := dom.descend(t, "systemupdates", 0)
			if kids := dom.element(t, "systemupdates").Kids; line.Text != detail || !strings.Contains(" "+line.Class+" ", " warnc ") || kids != 2 {
				t.Errorf("the first line reads %q in class %q, %d children drawn, want %q in warnc above the one row", line.Text, line.Class, kids, detail)
			}
		})
	}

	for name, update := range map[string]map[string]any{
		"no update section":                  nil,
		"a verify step with no detail":       systemUpdateRunWithSteps("ok", updateStep("verify", "ok", "")),
		"a verify step naming another fault": systemUpdateRunWithSteps("ok", updateStep("verify", "ok", "2 polecats left")),
		"a drift detail on another step":     systemUpdateRunWithSteps("ok", updateStep("install", "ok", "render drift: unreadable")),
	} {
		t.Run("draws no warning for "+name, func(t *testing.T) {
			t.Parallel()

			dom := newPageDOM(t)
			dom.call(t, "renderSystemUpdates", reading(update))
			if got := dom.element(t, "systemupdates").Kids; got != 1 {
				t.Errorf("the pane drew %d children for %s, want the one commit row and no warning", got, name)
			}
		})
	}

	t.Run("a changed update redraws the pane", func(t *testing.T) {
		t.Parallel()

		dom := newPageDOMOpening(t, "systemupdates")
		if dom.fold(t, "systemupdates").Collapsed {
			t.Fatal("the System updates section is open here, so its body is what a push draws")
		}
		draws := countPaneDraws(t, dom, "systemupdates")
		pushState(t, dom, reading(nil))
		// The same commits and no update: nothing the pane reads has moved.
		pushState(t, dom, reading(nil))
		if got := draws(); got != 1 {
			t.Errorf("the same reading drew #systemupdates %d times, want the one draw it had", got)
		}
		pushState(t, dom, reading(systemUpdateRunWithSteps("ok", updateStep("verify", "ok", "render drift: unreadable"))))
		if got := draws(); got != 2 {
			t.Errorf("a changed update drew #systemupdates %d times, want 2", got)
		}
	})
}
