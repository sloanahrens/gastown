package dashboard

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The Maintenance jobs pane draws the Jobs section the hub folds `gt jobs
// --json` into (jobs.go): a heading line over the rows naming each column, one
// line per family of live jobs with its count and the chip of its worst member,
// a family's rows under its line when the reader opens it, a switched-off line
// after the families, and a line saying so when the read behind the list failed
// or went old. The tests drive the page's own render function over a reading and
// read back the elements it drew. Where a row sits, it sits behind the heading
// line, which is the pane's first child whenever the pane draws a row.

// jobsPaneRead is one jobs read's status as the server sends it: fresh unless
// the test says otherwise.
func jobsPaneRead(extra map[string]any) map[string]any {
	read := map[string]any{
		"at":        time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
		"every_sec": 300,
	}
	for k, v := range extra {
		read[k] = v
	}
	return read
}

// jobsPaneState is a reading holding the Jobs section and the status of the
// read behind it. A nil read leaves the status out, the way a source that has
// not reported looks.
func jobsPaneState(read map[string]any, rows ...any) map[string]any {
	st := map[string]any{"jobs": map[string]any{"rows": rows}}
	if read != nil {
		st["reads"] = map[string]any{"jobs": read}
	}
	return st
}

// jobPaneRow is one job as the section carries it: a name, a state and the last
// run's outcome.
func jobPaneRow(name, state, outcome string) map[string]any {
	return map[string]any{"name": name, "state": state, "outcome": outcome}
}

// drawJobs makes st the page's reading and draws the pane from it, the way the
// page draws it when a reading arrives. The page's own click handler redraws
// from the same `state`, so a test that clicks reads what the reader would.
func drawJobs(t *testing.T, dom *pageDOM, st map[string]any) {
	t.Helper()

	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("encoding the reading: %v", err)
	}
	if _, err := dom.vm.RunString("state = " + string(raw) + "; renderJobs(state);"); err != nil {
		t.Fatalf("drawing the jobs pane: %v", err)
	}
}

// drawJobsOnPush makes st the page's reading and runs the page's push, which
// draws a pane only when a reading it names has moved.
func drawJobsOnPush(t *testing.T, dom *pageDOM, st map[string]any) {
	t.Helper()

	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("encoding the reading: %v", err)
	}
	if _, err := dom.vm.RunString("state = " + string(raw) + "; renderAll();"); err != nil {
		t.Fatalf("drawing the page: %v", err)
	}
}

// clickJobRow delivers the browser's click on one drawn row or family line. row
// is its child index, so the heading line is 0.
func clickJobRow(t *testing.T, dom *pageDOM, row int) {
	t.Helper()

	if _, err := dom.vm.RunString(`__click(__byId["jobs"].children[` + strconv.Itoa(row) + `])`); err != nil {
		t.Fatalf("clicking job row %d: %v", row, err)
	}
}

// pressJobRow delivers the browser's keydown on one drawn row.
func pressJobRow(t *testing.T, dom *pageDOM, row int, key string) {
	t.Helper()

	js := `__fireOn(__byId["jobs"].children[` + strconv.Itoa(row) + `], "keydown", {key: ` +
		strconv.Quote(key) + `, preventDefault: function () {}})`
	if _, err := dom.vm.RunString(js); err != nil {
		t.Fatalf("pressing %q on job row %d: %v", key, row, err)
	}
}

// jobRowChip reads back one row's chip: its class, its words and its title.
func jobRowChip(t *testing.T, dom *pageDOM, row int) drawn {
	t.Helper()
	return dom.descend(t, "jobs", row, 1)
}

// openJobsOther opens the Other family's line when the draw left it shut. The
// heading line and a shut family's line are the pane's only children then, so a
// family with a failed member, which opens by itself, is not clicked.
func openJobsOther(t *testing.T, dom *pageDOM) {
	t.Helper()
	if dom.element(t, "jobs").Kids == 2 {
		clickJobRow(t, dom, 1)
	}
}

// The pane draws one row per job, and the row's chip wears the worst thing true
// of the job, never green for a job the report does not vouch for: ok is green,
// a failed run and an overdue job are red, and a job that never ran or whose
// state nobody named is amber or grey. Run: go test ./internal/dashboard/ -run
// TestJobsPane
func TestJobsPaneDrawsARowPerJobWithItsColour(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, state, outcome, cls, words string
	}{
		{"ok", "ok", "ok", "good", "✓ ok"},
		{"failed", "ok", "failed", "badc", "✗ failed"},
		{"overdue", "overdue", "ok", "badc", "✗ overdue"},
		{"never ran", "never_run", "", "warnc", "◌ no record"},
		{"unknown", "unknown", "", "absent", "? unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dom := newPageDOM(t)
			drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil), jobPaneRow("dolt_gc", tc.state, tc.outcome)))
			openJobsOther(t, dom)
			if got := dom.element(t, "jobs").Kids; got != 3 {
				t.Fatalf("the pane drew %d children for one job, want its heading, family line and row", got)
			}
			if got := dom.descend(t, "jobs", 2, 0).Text; got != "dolt_gc" {
				t.Errorf("the row names %q, want the job's dolt_gc", got)
			}
			chip := jobRowChip(t, dom, 2)
			if chip.Class != "tag "+tc.cls {
				t.Errorf("%s job: chip wears %q, want %q", tc.name, chip.Class, "tag "+tc.cls)
			}
			if chip.Text != tc.words {
				t.Errorf("%s job: chip reads %q, want %q", tc.name, chip.Text, tc.words)
			}
		})
	}

	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil),
		jobPaneRow("dolt_gc", "ok", "ok"),
		jobPaneRow("node_disk", "never_run", ""),
		jobPaneRow("ci_prune", "overdue", "ok")))
	openJobsOther(t, dom)
	if got := dom.element(t, "jobs").Kids; got != 5 {
		t.Errorf("the pane drew %d children for three jobs, want the heading, the family line and 3 rows", got)
	}
}

// TestJobsPaneDrawsAnOffJob is the page's side of gt-jukudk: a state off draws
// grey with ○ and the word off, never the grey "?" unknown, and a pane of only
// off jobs earns no amber heading icon. The off row now sits behind the folded
// line (gt-ckjgki), so the test opens it before reading the chip.
func TestJobsPaneDrawsAnOffJob(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil), jobPaneRow("dolt_gc", "off", "ok")))
	clickJobRow(t, dom, 1)
	if chip := jobRowChip(t, dom, 2); chip.Class != "tag absent" || chip.Text != "○ off" {
		t.Errorf("an off job's chip is %q reading %q, want %q reading %q", chip.Class, chip.Text, "tag absent", "○ off")
	}
	if ico := dom.element(t, "jobsico"); ico.Class != "suico" || ico.Text != "–" {
		t.Errorf("a pane of only off jobs wears %q reading %q, want the neutral %q reading %q", ico.Class, ico.Text, "suico", "–")
	}
}

// TestJobsPaneNoCadenceIsNeutral is the page's side of gt-8c9wde: no cadence draws grey.
func TestJobsPaneNoCadenceIsNeutral(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil), jobPaneRow("dolt_gc", "no_cadence", "ok")))
	openJobsOther(t, dom)
	if chip := jobRowChip(t, dom, 2); chip.Class != "tag absent" || chip.Text != "◌ no cadence" {
		t.Errorf("a no_cadence job's chip is %q reading %q, want %q reading %q", chip.Class, chip.Text, "tag absent", "◌ no cadence")
	}
	if ico := dom.element(t, "jobsico"); ico.Class != "suico" || ico.Text != "–" {
		t.Errorf("a pane of only no_cadence jobs wears %q reading %q, want the neutral %q reading %q", ico.Class, ico.Text, "suico", "–")
	}
}

// A row draws the last run's age, how long it took, and the headline stat in
// the unit the stat's name gives: a byte count in GiB, a percentage as itself,
// and milliseconds as a duration.
func TestJobsPaneDrawsLastRunDurationAndHeadline(t *testing.T) {
	t.Parallel()

	lastRun := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil),
		map[string]any{
			"name": "dolt_gc", "state": "ok", "outcome": "ok",
			"last_run":    lastRun,
			"duration_ms": 3000,
			"headline":    map[string]any{"name": "reclaimed_bytes", "value": 5 * 1024 * 1024 * 1024},
		},
		map[string]any{
			"name": "node_disk", "state": "ok", "outcome": "ok",
			"headline": map[string]any{"name": "used_percent", "value": 42},
		},
		map[string]any{
			"name": "ci_prune", "state": "ok", "outcome": "ok",
			"headline": map[string]any{"name": "duration_ms", "value": 125000},
		},
		map[string]any{
			"name": "mystery", "state": "ok", "outcome": "ok",
			"headline": map[string]any{"name": "reviews", "value": 7},
		}))
	openJobsOther(t, dom)
	for _, tc := range []struct {
		row  int
		cell int
		want string
	}{
		{0, 2, "2h00m"}, {0, 3, "3s"}, {0, 4, "5.0 GiB reclaimed"},
		{1, 2, "no run recorded"}, {1, 4, "42%"},
		{2, 4, "2m"},
		{3, 4, "7 reviews"},
	} {
		if got := dom.descend(t, "jobs", tc.row+2, tc.cell).Text; got != tc.want {
			t.Errorf("row %d cell %d reads %q, want %q", tc.row, tc.cell, got, tc.want)
		}
	}
}

// A job's reclaimed_bytes headline names which way the figure went: at or
// above zero it is space reclaimed, below zero it is the footprint the gc
// grew, drawn with the size positive. The other byte stats keep their plain
// GiB figure.
func TestJobsPaneNamesReclaimedBytes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, stat string
		value      int
		want       string
	}{
		{"reclaimed", "reclaimed_bytes", 5 * 1024 * 1024 * 1024, "5.0 GiB reclaimed"},
		{"nothing reclaimed", "reclaimed_bytes", 0, "0.0 GiB reclaimed"},
		{"grew the database", "reclaimed_bytes", -2 * 1024 * 1024 * 1024, "grew 2.0 GiB"},
		{"build cache keeps its plain figure", "build_cache_bytes", 5 * 1024 * 1024 * 1024, "5.0 GiB"},
		{"bytes freed keeps its plain figure", "bytes_freed", 3 * 1024 * 1024 * 1024, "3.0 GiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dom := newPageDOM(t)
			drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil), map[string]any{
				"name": "dolt_gc", "state": "ok", "outcome": "ok",
				"headline": map[string]any{"name": tc.stat, "value": tc.value},
			}))
			openJobsOther(t, dom)
			if got := dom.descend(t, "jobs", 2, 4).Text; got != tc.want {
				t.Errorf("%s=%d reads %q, want %q", tc.stat, tc.value, got, tc.want)
			}
		})
	}
}

// A click on a row opens the job's newest runs under it, each with its age,
// its duration and its outcome, and the same click closes it again. Enter and
// Space open it too, the way a button answers the keyboard.
func TestJobsPaneOpensTheNewestRunsOnAClick(t *testing.T) {
	t.Parallel()

	at := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }
	runs := []any{
		map[string]any{"started_at": at(-3 * time.Hour), "ended_at": at(-2 * time.Hour), "outcome": "ok"},
		map[string]any{"started_at": at(-5 * time.Hour), "ended_at": at(-4 * time.Hour), "outcome": "failed"},
		map[string]any{"started_at": at(-7 * time.Hour), "ended_at": at(-6 * time.Hour)},
		map[string]any{"started_at": at(-9 * time.Hour), "ended_at": at(-8 * time.Hour), "outcome": "refused"},
		map[string]any{"started_at": at(-11 * time.Hour), "ended_at": at(-10 * time.Hour), "outcome": "mystery"},
	}
	row := jobPaneRow("dolt_gc", "ok", "ok")
	row["runs"] = runs
	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil), row))
	openJobsOther(t, dom)

	const closedKids = 4 // name, chip, last run, duration; no headline on this row
	if got := dom.descend(t, "jobs", 2).Kids; got != closedKids {
		t.Fatalf("a closed row holds %d children, want %d", got, closedKids)
	}
	if got := pageExpr(t, dom, `String(__byId["jobs"].children[2].getAttribute("aria-expanded"))`); got != "false" {
		t.Errorf("a closed row's aria-expanded reads %q, want false", got)
	}

	clickJobRow(t, dom, 2)
	if got := pageExpr(t, dom, `String(__byId["jobs"].children[2].getAttribute("aria-expanded"))`); got != "true" {
		t.Errorf("an opened row's aria-expanded reads %q, want true", got)
	}
	if got := dom.descend(t, "jobs", 2, closedKids).Kids; got != 5 {
		t.Fatalf("the opened row holds %d runs, want the newest 5", got)
	}
	for i, want := range []struct{ words, text string }{
		{"2h00m ago", "60m"}, {"4h00m ago", "60m"}, {"6h00m ago", "60m"}, {"8h00m ago", "60m"}, {"10h00m ago", "60m"},
	} {
		line := dom.descend(t, "jobs", 2, closedKids, i)
		if got := line.Text; !strings.Contains(got, want.words) || !strings.Contains(got, want.text) {
			t.Errorf("run %d reads %q, want its age %q and duration %q", i, got, want.words, want.text)
		}
	}
	for i, want := range []struct{ cls, words string }{
		{"tag good", "✓ ok"},
		{"tag badc", "✗ failed"},
		{"tag absent", "– no-op"},
		{"tag warnc", "◌ refused"},
		{"tag absent", "? unknown"},
	} {
		chip := dom.descend(t, "jobs", 2, closedKids, i, 2)
		if chip.Class != want.cls || chip.Text != want.words {
			t.Errorf("run %d chip is %q reading %q, want %q reading %q", i, chip.Class, chip.Text, want.cls, want.words)
		}
	}

	clickJobRow(t, dom, 2)
	if got := dom.descend(t, "jobs", 2).Kids; got != closedKids {
		t.Errorf("the second click left the row holding %d children, want it closed at %d", got, closedKids)
	}

	pressJobRow(t, dom, 2, "Enter")
	if got := dom.descend(t, "jobs", 2).Kids; got != closedKids+1 {
		t.Errorf("Enter left the row holding %d children, want the runs opened", got)
	}
	pressJobRow(t, dom, 2, " ")
	if got := dom.descend(t, "jobs", 2).Kids; got != closedKids {
		t.Errorf("Space left the row holding %d children, want it closed", got)
	}
}

// TestJobsPaneFoldsOffJobs is gt-ckjgki: the switched-off jobs wait behind one
// line at the end of the list that opens on a click or the keyboard and stays
// open across a redraw, and a list with no off row draws no line.
func TestJobsPaneFoldsOffJobs(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil),
		jobPaneRow("dolt_gc", "ok", "ok"),
		jobPaneRow("patrol_a", "off", "ok"),
		jobPaneRow("patrol_b", "off", "ok")))
	if got := dom.element(t, "jobs").Kids; got != 3 {
		t.Fatalf("a closed pane drew %d children, want the heading, the family line and the off line", got)
	}
	if got := dom.descend(t, "jobs", 2).Text; got != "2 switched off" {
		t.Errorf("the line reads %q, want %q", got, "2 switched off")
	}
	if got := dom.element(t, "jobsnote").Text; got != "3 jobs" {
		t.Errorf("the header counts %q, want the off rows in it: %q", got, "3 jobs")
	}
	clickJobRow(t, dom, 2)
	if got := dom.element(t, "jobs").Kids; got != 5 {
		t.Fatalf("a click drew %d children, want the heading, the family line, the off line and both off rows", got)
	}
	if got := dom.descend(t, "jobs", 3, 0).Text; got != "patrol_a" {
		t.Errorf("the first off row names %q, want patrol_a", got)
	}
	if _, err := dom.vm.RunString("renderJobs(state)"); err != nil {
		t.Fatalf("redrawing the jobs pane: %v", err)
	}
	if got := dom.element(t, "jobs").Kids; got != 5 {
		t.Errorf("a redraw left %d children, want the off rows still open", got)
	}
	pressJobRow(t, dom, 2, " ")
	if got := dom.element(t, "jobs").Kids; got != 3 {
		t.Errorf("Space left %d children, want the line closed", got)
	}
	pressJobRow(t, dom, 2, "Enter")
	if got := dom.element(t, "jobs").Kids; got != 5 {
		t.Errorf("Enter left %d children, want the off rows open", got)
	}

	// A list with no off row draws no line.
	dom = newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil),
		jobPaneRow("dolt_gc", "ok", "ok"), jobPaneRow("node_disk", "never_run", "")))
	openJobsOther(t, dom)
	if got := dom.element(t, "jobs").Kids; got != 4 {
		t.Errorf("a pane with no off row drew %d children, want the heading, the Other line and its two rows", got)
	}
}

// A state or an outcome the page does not name is drawn unknown, never as a job
// that is well, and a job that never ran stays amber even when its last run's
// outcome is ok.
func TestJobsPaneRefusesAnUnnamedStateOrOutcome(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, state, outcome, cls, words string
	}{
		{"an unnamed state", "mystery", "ok", "absent", "? unknown"},
		{"an unnamed outcome", "ok", "mystery", "absent", "? unknown"},
		{"unknown state with an ok outcome", "unknown", "ok", "absent", "? unknown"},
		{"never run with an ok outcome", "never_run", "ok", "warnc", "◌ no record"},
		{"ok state, deferred run", "ok", "deferred", "warnc", "◌ deferred"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dom := newPageDOM(t)
			drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil), jobPaneRow("dolt_gc", tc.state, tc.outcome)))
			openJobsOther(t, dom)
			chip := jobRowChip(t, dom, 2)
			if chip.Class != "tag "+tc.cls || chip.Text != tc.words {
				t.Errorf("%s: chip is %q reading %q, want %q reading %q", tc.name, chip.Class, chip.Text, "tag "+tc.cls, tc.words)
			}
		})
	}
}

// The pane is a fold in the left column, above System updates and Beads, and
// the page's push table points the section at it: a reading that arrives draws
// the pane, and a reader who opens the section draws it too.
func TestJobsPaneIsALeftColumnFold(t *testing.T) {
	t.Parallel()

	left, right := pageColumnKeys(t)
	if !slices.Contains(left, "jobs") {
		t.Errorf("the left column holds %v, with no Maintenance jobs pane", left)
	}
	if slices.Contains(right, "jobs") {
		t.Error("the Maintenance jobs pane is also in the right column")
	}

	dom := newPageDOM(t)
	if got := pageExpr(t, dom, `PANES.jobs.sec + "|" + PANES.jobs.body.join(",")`); got != "jobs|jobs" {
		t.Errorf("the push table points %q, want the jobs section and body", got)
	}
	raw, err := json.Marshal(jobsPaneState(jobsPaneRead(nil), jobPaneRow("dolt_gc", "ok", "ok")))
	if err != nil {
		t.Fatalf("encoding the reading: %v", err)
	}
	dom.press(t, "jobs", "click")
	if _, err := dom.vm.RunString("state = " + string(raw) + "; renderAll();"); err != nil {
		t.Fatalf("drawing the reading: %v", err)
	}
	if got := dom.element(t, "jobs").Kids; got != 2 {
		t.Errorf("the redraw drew %d children, want the heading and the one family line of the reading", got)
	}
}

// A read that failed or went old says so above the list, and the kept rows are
// greyed rather than drawn as current. A first read that failed with no good
// list says that, not "no jobs". Run: go test ./internal/dashboard/ -run
// TestJobsPaneStale
func TestJobsPaneStaleSaysSo(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name                                string
		read                                map[string]any
		line, lineText, noteClass, noteText string
	}{
		{"an aged read", jobsPaneRead(map[string]any{"stale": true}),
			"surow warnc", "this job list is stale", "r warnc", "2 jobs · stale"},
		{"a failed read", jobsPaneRead(map[string]any{"error": true, "stale": true}),
			"surow badc", "the read failed; this is the last good list", "r badc", "2 jobs · read failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dom := newPageDOM(t)
			drawJobs(t, dom, jobsPaneState(tc.read,
				jobPaneRow("dolt_gc", "ok", "ok"), jobPaneRow("node_disk", "never_run", "")))
			if got := dom.element(t, "jobs").Kids; got != 3 {
				t.Fatalf("the pane drew %d children, want the stale line, the heading and the family line", got)
			}
			line := dom.descend(t, "jobs", 0)
			if line.Class != tc.line || line.Text != tc.lineText {
				t.Errorf("%s: the pane leads with %q reading %q, want %q reading %q", tc.name, line.Class, line.Text, tc.line, tc.lineText)
			}
			if got := dom.element(t, "jobs").Class; !strings.Contains(got, "stale") {
				t.Errorf("%s: the pane wears %q, want the kept rows greyed", tc.name, got)
			}
			note := dom.element(t, "jobsnote")
			if note.Class != tc.noteClass || note.Text != tc.noteText {
				t.Errorf("%s: the note is %q reading %q, want %q reading %q", tc.name, note.Class, note.Text, tc.noteClass, tc.noteText)
			}
		})
	}
}

// A first read that failed leaves no list to keep, and the pane says that
// rather than drawing an empty list as a town with no jobs.
func TestJobsPaneAFailedFirstReadSaysNoList(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(map[string]any{"error": true, "stale": true})))
	if got := dom.element(t, "jobs").Kids; got != 1 {
		t.Fatalf("the pane drew %d children, want the one line", got)
	}
	line := dom.descend(t, "jobs", 0)
	if line.Class != "surow badc" || line.Text != "the read failed; no job list has been read" {
		t.Errorf("the pane reads %q in %q, want the failed-read line", line.Text, line.Class)
	}
}

// A pane with no section yet says the jobs have not been read, or that they are
// being read, rather than drawing "no jobs" for a reading that never arrived.
func TestJobsPaneWithNoListSaysSo(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		st   map[string]any
		want string
	}{
		{"never read", map[string]any{
			"jobs": nil,
			"reads": map[string]any{"jobs": map[string]any{
				"at": "0001-01-01T00:00:00Z", "every_sec": 300, "stale": true,
			}},
		}, "the jobs have not been read"},
		{"no read yet", map[string]any{}, "reading the jobs…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dom := newPageDOM(t)
			drawJobs(t, dom, tc.st)
			line := dom.descend(t, "jobs", 0)
			if line.Text != tc.want {
				t.Errorf("%s: the pane reads %q, want %q", tc.name, line.Text, tc.want)
			}
		})
	}
}

// The pane follows the read's own status on a push: with the same job list and
// only the read gone stale, the push redraws the pane and says so. A read list
// that left out readInput(s, "jobs") would skip the draw and leave the stale
// list reading as current.
func TestJobsPaneStaleFollowsTheReadOnAPush(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	dom.press(t, "jobs", "click")
	fresh := jobsPaneState(jobsPaneRead(nil), jobPaneRow("dolt_gc", "ok", "ok"))
	drawJobsOnPush(t, dom, fresh)
	if got := dom.element(t, "jobs").Kids; got != 2 {
		t.Fatalf("the first push drew %d children, want the heading and the one family line", got)
	}

	aged := jobsPaneState(jobsPaneRead(map[string]any{"stale": true}), jobPaneRow("dolt_gc", "ok", "ok"))
	drawJobsOnPush(t, dom, aged)
	if got := dom.element(t, "jobs").Kids; got != 3 {
		t.Fatalf("the push after the read aged drew %d children, want the stale line, the heading and the family line", got)
	}
	if got := dom.descend(t, "jobs", 0).Text; got != "this job list is stale" {
		t.Errorf("the push read %q, want the stale line", got)
	}
}

// TestJobsPaneSortsWorstFirst is gt-imirfp: the jobs that need attention draw
// at the top, worst first, and rows of equal rank keep the order the feed sent.
// The feed object itself is left in the order the hub sent it. The rows hold no
// family, so they fold under Other, which opens by itself for the failed job.
func TestJobsPaneSortsWorstFirst(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil),
		jobPaneRow("ok_a", "ok", "ok"),
		jobPaneRow("refused_a", "ok", "refused"),
		jobPaneRow("never_a", "never_run", ""),
		jobPaneRow("unknown_a", "mystery", "ok"),
		jobPaneRow("no_cadence_a", "no_cadence", "ok"),
		jobPaneRow("deferred_a", "ok", "deferred"),
		jobPaneRow("failed_a", "ok", "failed"),
		jobPaneRow("overdue_a", "overdue", "ok"),
		jobPaneRow("ok_b", "ok", "ok"),
		jobPaneRow("refused_b", "ok", "refused")))
	openJobsOther(t, dom)

	want := []string{"unknown_a", "overdue_a", "failed_a", "refused_a", "never_a", "deferred_a", "refused_b", "ok_a", "no_cadence_a", "ok_b"}
	if got := dom.element(t, "jobs").Kids; got != len(want)+2 {
		t.Fatalf("the pane drew %d children, want the heading, the family line and %d rows", got, len(want))
	}
	for i, name := range want {
		if got := dom.descend(t, "jobs", i+2, 0).Text; got != name {
			t.Errorf("row %d names %q, want %q", i, got, name)
		}
	}

	if got := pageExpr(t, dom, `state.jobs.rows.map(r => r.name).join(",")`); got != "ok_a,refused_a,never_a,unknown_a,no_cadence_a,deferred_a,failed_a,overdue_a,ok_b,refused_b" {
		t.Errorf("drawing reordered the feed: %q", got)
	}
}

// TestJobsPaneFoldsLiveRowsIntoFamilies: one line per family, worst family first
// and then by name, with its count and its worst member's chip. A family's
// members draw only while it is open, and the open state survives a redraw.
func TestJobsPaneFoldsLiveRowsIntoFamilies(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil),
		map[string]any{"name": "gc_a", "family": "gc", "state": "ok", "outcome": "ok"},
		map[string]any{"name": "disk_a", "family": "disk", "state": "never_run"},
		map[string]any{"name": "prune_a", "family": "prune", "state": "overdue", "outcome": "ok"},
		map[string]any{"name": "gc_b", "family": "gc", "state": "ok", "outcome": "ok"}))
	if got := dom.element(t, "jobs").Kids; got != 4 {
		t.Fatalf("the pane drew %d children, want the heading and three family lines and no member row", got)
	}
	for i, want := range []struct{ name, count, chip string }{
		{"prune", "1 job", "✗ overdue"}, {"disk", "1 job", "◌ no record"}, {"gc", "2 jobs", "✓ ok"},
	} {
		if got := dom.descend(t, "jobs", i+1, 0).Text; got != want.name {
			t.Errorf("line %d names %q, want %q", i, got, want.name)
		}
		if got := dom.descend(t, "jobs", i+1, 1).Text; got != want.count {
			t.Errorf("line %d counts %q, want %q", i, got, want.count)
		}
		if got := dom.descend(t, "jobs", i+1, 2).Text; got != want.chip {
			t.Errorf("line %d chip reads %q, want %q", i, got, want.chip)
		}
	}

	clickJobRow(t, dom, 3)
	if got := dom.element(t, "jobs").Kids; got != 6 {
		t.Fatalf("a click drew %d children, want the heading, the gc line and its two rows", got)
	}
	if _, err := dom.vm.RunString("renderJobs(state)"); err != nil {
		t.Fatalf("redrawing the jobs pane: %v", err)
	}
	if got := dom.element(t, "jobs").Kids; got != 6 {
		t.Errorf("a redraw left %d children, want the gc family still open at 6", got)
	}
	clickJobRow(t, dom, 3)
	if got := dom.element(t, "jobs").Kids; got != 4 {
		t.Errorf("a second click left %d children, want the gc family shut at 4", got)
	}
}

// TestJobsPaneOpensAFailedFamilyOnFirstDraw: a family holding a failed member opens
// by itself on the first draw, its failed member first. A reader who shuts it
// keeps it shut across a redraw, since it has not turned failed anew.
func TestJobsPaneOpensAFailedFamilyOnFirstDraw(t *testing.T) {
	t.Parallel()

	rows := []any{map[string]any{"name": "gc_fail", "family": "gc", "state": "ok", "outcome": "failed"}}
	for _, name := range []string{"gc_1", "gc_2", "gc_3", "gc_4"} {
		rows = append(rows, map[string]any{"name": name, "family": "gc", "state": "ok", "outcome": "ok"})
	}
	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil), rows...))
	if got := dom.element(t, "jobs").Kids; got != 7 {
		t.Fatalf("the first draw drew %d children, want the heading, the family line and its five rows", got)
	}
	if chip := dom.descend(t, "jobs", 1, 2); chip.Class != "tag badc" || chip.Text != "✗ failed" {
		t.Errorf("the family line's chip is %q reading %q, want the failed chip", chip.Class, chip.Text)
	}
	if got := dom.descend(t, "jobs", 2, 0).Text; got != "gc_fail" {
		t.Errorf("the first member row names %q, want gc_fail", got)
	}
	clickJobRow(t, dom, 1)
	if _, err := dom.vm.RunString("renderJobs(state)"); err != nil {
		t.Fatalf("redrawing the jobs pane: %v", err)
	}
	if got := dom.element(t, "jobs").Kids; got != 2 {
		t.Errorf("a shut family drew %d children after a redraw, want it still shut at 2", got)
	}
}

// TestJobsPaneFamilyOfOkAndNoCadenceReadsOk: no cadence ranks as ok (gt-8c9wde), so
// a family of ok and no-cadence rows reads ok whichever of them comes first.
func TestJobsPaneFamilyOfOkAndNoCadenceReadsOk(t *testing.T) {
	t.Parallel()

	cadence := jobPaneRow("cadence_a", "no_cadence", "ok")
	ok := jobPaneRow("ok_a", "ok", "ok")
	for _, order := range [][]any{{cadence, ok}, {ok, cadence}} {
		dom := newPageDOM(t)
		drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil), order...))
		if chip := dom.descend(t, "jobs", 1, 2); chip.Class != "tag good" || chip.Text != "✓ ok" {
			t.Errorf("the family reads %q in %q, want %q in %q", chip.Text, chip.Class, "✓ ok", "tag good")
		}
	}
}

// TestJobsPaneFoldsOtherAndOffRows: a row with no family lands under Other, and a
// switched-off row folds behind its own line after the families, whatever its
// family says.
func TestJobsPaneFoldsOtherAndOffRows(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil),
		jobPaneRow("dolt_gc", "ok", "ok"),
		map[string]any{"name": "node_disk", "family": "disk", "state": "never_run"},
		map[string]any{"name": "patrol_a", "family": "disk", "state": "off", "outcome": "ok"}))
	if got := dom.element(t, "jobs").Kids; got != 4 {
		t.Fatalf("the pane drew %d children, want the heading, the disk and Other lines and the off line", got)
	}
	for i, want := range []string{"disk", "Other"} {
		if got := dom.descend(t, "jobs", i+1, 0).Text; got != want {
			t.Errorf("line %d names %q, want %q", i, got, want)
		}
	}
	if got := dom.descend(t, "jobs", 3).Text; got != "1 switched off" {
		t.Errorf("the off line reads %q, want %q", got, "1 switched off")
	}
	clickJobRow(t, dom, 2)
	if got := dom.descend(t, "jobs", 3, 0).Text; got != "dolt_gc" {
		t.Errorf("the first Other row names %q, want dolt_gc", got)
	}
}

// The pane header's icon follows the worst chip the pane drew: red above amber,
// and the heading's muted dash while every job is well or the list is empty. A
// grey unknown job earns no colour, as the System updates pane's icon does.
func TestJobsPaneStaleHeaderIconFollowsTheWorst(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		rows  []any
		class string
		glyph string
	}{
		{"every job ok", []any{jobPaneRow("dolt_gc", "ok", "ok")}, "suico", "–"},
		{"a job that never ran", []any{jobPaneRow("dolt_gc", "ok", "ok"), jobPaneRow("node_disk", "never_run", "")}, "suico warnc", "◌"},
		{"a failed job", []any{jobPaneRow("dolt_gc", "ok", "ok"), jobPaneRow("ci_prune", "ok", "failed")}, "suico badc", "✗"},
		{"an overdue job above a failed one", []any{jobPaneRow("ci_prune", "ok", "failed"), jobPaneRow("node_disk", "overdue", "ok")}, "suico badc", "✗"},
		{"an unknown job", []any{jobPaneRow("mystery", "unknown", "")}, "suico", "–"},
		{"no jobs", nil, "suico", "–"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dom := newPageDOM(t)
			drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil), tc.rows...))
			ico := dom.element(t, "jobsico")
			if ico.Class != tc.class || ico.Text != tc.glyph {
				t.Errorf("%s: the icon wears %q reading %q, want %q reading %q", tc.name, ico.Class, ico.Text, tc.class, tc.glyph)
			}
		})
	}
}

// TestJobsPaneHeadsItsColumns: with rows the pane's first child is a heading line
// naming each column in the order the rows draw them, each with a title saying
// what the column holds.
func TestJobsPaneHeadsItsColumns(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil), jobPaneRow("dolt_gc", "ok", "ok")))
	head := dom.descend(t, "jobs", 0)
	if head.Class != "surow jobshead" || head.Kids != 5 {
		t.Fatalf("the first child wears %q holding %d children, want the heading line of five", head.Class, head.Kids)
	}
	for i, want := range []string{"job", "status", "last run", "took", "figure"} {
		col := dom.descend(t, "jobs", 0, i)
		if col.Text != want {
			t.Errorf("heading %d reads %q, want %q", i, col.Text, want)
		}
		if col.Title == "" {
			t.Errorf("heading %q has no title", want)
		}
	}
}

// TestJobsPaneNoHeadingWithoutRows: a pane that draws no row draws no heading
// line, only the line saying there are no jobs.
func TestJobsPaneNoHeadingWithoutRows(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil)))
	if got := dom.element(t, "jobs").Kids; got != 1 {
		t.Fatalf("the pane drew %d children with no rows, want the no-jobs line alone", got)
	}
	if got := dom.descend(t, "jobs", 0).Text; got != "no jobs" {
		t.Errorf("the pane reads %q, want %q", got, "no jobs")
	}
}

// TestJobsPaneNameTitleIsAbout: a row's name is titled with the job's about
// sentence, and a row with none keeps no title.
func TestJobsPaneNameTitleIsAbout(t *testing.T) {
	t.Parallel()

	described := jobPaneRow("dolt_gc", "ok", "ok")
	described["about"] = "Packs the town database."
	dom := newPageDOM(t)
	drawJobs(t, dom, jobsPaneState(jobsPaneRead(nil), described, jobPaneRow("node_disk", "ok", "ok")))
	openJobsOther(t, dom)
	if got := dom.descend(t, "jobs", 2, 0).Title; got != "Packs the town database." {
		t.Errorf("the described job's name is titled %q, want its about sentence", got)
	}
	if got := dom.descend(t, "jobs", 3, 0).Title; got != "" {
		t.Errorf("the undescribed job's name is titled %q, want no title", got)
	}
}

// TestJobsParseCarriesAbout: the report's about sentence reaches the row the pane
// draws, trimmed, and a row the report gives none for has none.
func TestJobsParseCarriesAbout(t *testing.T) {
	t.Parallel()

	j, err := ParseJobs([]byte(`[{"name":"dolt_gc","state":"ok","about":"  Packs the town database.  "},{"name":"node_disk","state":"ok"}]`))
	if err != nil {
		t.Fatalf("ParseJobs: %v", err)
	}
	if got := j.Rows[0].About; got != "Packs the town database." {
		t.Errorf("the first row's about reads %q, want its sentence trimmed", got)
	}
	if got := j.Rows[1].About; got != "" {
		t.Errorf("a row with no about reads %q, want none", got)
	}
}
