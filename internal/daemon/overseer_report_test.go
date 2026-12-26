package daemon

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/crewfresh"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/question"
	townreport "github.com/steveyegge/gastown/internal/report"
)

var updateOverseerGolden = flag.Bool("update-overseer-golden", false, "rewrite the overseer report golden files")

var overseerTestLoc = time.FixedZone("CDT", -5*3600)

func overseerAt(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// overseerStore is a fake bd for one store: beadsfake plus the rejection list
// the hour report asks for.
type overseerStore struct{ *beadsfake.Fake }

func (overseerStore) RejectedSince(time.Time) ([]*beads.Issue, error) { return nil, nil }

// overseerWorld is the fixture town the report reads: its stores, seats,
// dispatcher answer and health line, each replaceable by a failing one.
type overseerWorld struct {
	town   string
	now    time.Time
	stores map[string]*overseerStore
	seats  func() ([]townreport.SeatWork, error)
	left   func() (townreport.DispatchLeft, error)
	health func() (string, error)
	rigs   func() ([]string, error)
	logf   func(string, ...any)
}

func newOverseerWorld(t *testing.T, now string) *overseerWorld {
	t.Helper()
	town := t.TempDir()
	// The hour sections read the attention state; without a file their row
	// would name the temp directory.
	writeOverseerFile(t, filepath.Join(town, ".runtime", "attention", "state.json"),
		`{"updated":"2026-10-14T20:59:50Z","items":[]}`)

	hq, gastown := beadsfake.New(), beadsfake.New()
	hq.Seed(beads.Issue{
		ID: "hq-q1", Title: "Retire the cron prompt?", Status: "open",
		Labels:    []string{question.Label},
		CreatedAt: "2026-10-14T17:05:00Z",
		Description: "## Question\nShould the cron prompt go?\n\n## Recommended answer\nYes.\n\n" +
			"## Held work\n- gt-hold1 first\n- gt-hold2 second\n",
	}, beads.Issue{
		ID: "hq-q2", Title: "Which seat class?", Status: "open",
		Labels:      []string{question.Label},
		CreatedAt:   "2026-10-14T19:40:00Z",
		Description: "## Question\nWhich?\n\n## Recommended answer\nThe pool.\n\n## Held work\nnone\n",
	})
	gastown.Seed(
		beads.Issue{ID: "gt-done1", Title: "Add the thing", Status: "closed", ClosedAt: "2026-10-14T20:03:00Z"},
		beads.Issue{ID: "gt-done2", Title: "Fix the other\nthing", Status: "closed", ClosedAt: "2026-10-14T20:10:00Z"},
		beads.Issue{ID: "gt-before", Title: "Closed before the window", Status: "closed", ClosedAt: "2026-10-14T19:59:59Z"},
		beads.Issue{ID: "gt-after", Title: "Closed after the slot", Status: "closed", ClosedAt: "2026-10-14T20:15:30Z"},
		beads.Issue{ID: "gt-wip1", Title: "Work on the thing", Status: "hooked"},
	)
	return &overseerWorld{
		town: town,
		now:  overseerAt(now),
		stores: map[string]*overseerStore{
			"hq":      {hq},
			"gastown": {gastown},
		},
		seats: func() ([]townreport.SeatWork, error) {
			return []townreport.SeatWork{{Rig: "gastown", Polecat: "nux", Bead: "gt-wip1", Since: overseerAt("2026-10-14T20:03:33Z")}}, nil
		},
		left: func() (townreport.DispatchLeft, error) {
			return overseerReportLeftFrom(specDispatchTickReport{
				Dispatched: []specDispatchTickEntry{{Bead: "gt-n1", Rig: "gastown", Line: "gt-n1: would sling to gastown on claude-sonnet (free seat)"}},
				Skipped: []specDispatchTickEntry{
					{Bead: "gt-n2", Rig: "gastown", Line: "gt-n2: clean, per-tick limit 1 reached"},
					{Bead: "gt-n3", Rig: "gastown", Line: "gt-n3: no seat: claude-sonnet 2/2"},
					{Bead: "gt-n4", Rig: "gastown", Line: "gt-n4: clean, per-tick limit 1 reached"},
					{Bead: "gt-u1", Rig: "gastown", Line: "gt-u1: unshaped: missing ## Gate"},
				},
				Planning: []specDispatchTickEntry{{Bead: "gt-p1", Rig: "gastown", Line: "gt-p1: needs plan"}},
			})
		},
		health: func() (string, error) { return "GREEN tick 12s ago, 3 landed/24h", nil },
		rigs:   func() ([]string, error) { return []string{"gastown"}, nil },
		// The report's own log is only about the latest.md copy; a test that
		// wants those lines sets its own.
		logf: func(string, ...any) {},
	}
}

func writeOverseerFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (w *overseerWorld) store(name string) (townreport.BeadStore, error) {
	s, ok := w.stores[name]
	if !ok {
		return nil, fmt.Errorf("no beads directory for %s", name)
	}
	return s, nil
}

func (w *overseerWorld) seams() *overseerReportSeams {
	return &overseerReportSeams{
		now:  func() time.Time { return w.now },
		logf: w.logf,
		digest: func(slot, since time.Time) townreport.Digest {
			return townreport.Digest{
				Now: w.now, Slot: slot, Since: since,
				Rigs: w.rigs, Store: w.store,
				Seats: w.seats, Left: w.left, Health: w.health,
			}
		},
		hour: func(slot time.Time) townreport.HourRun {
			return townreport.HourRun{
				TownRoot: w.town,
				Loc:      overseerTestLoc,
				Until:    slot,
				Version:  "daemon",
				Commit:   "5e6f7a8b5e6f7a8b5e6f7a8b5e6f7a8b5e6f7a8b",
				Rigs:     w.rigs,
				Store:    w.store,
				MainTip: func(string) (townreport.Mains, error) {
					return townreport.Mains{SHA: "138368fd7571c0ffee00", CommitsBehind: 3}, nil
				},
			}
		},
	}
}

// overseerSeededReport is the text of a report a run left at a slot's name:
// the four sections the digest renders, so the daily files can be built from
// it the way they are from a report this run wrote.
const overseerSeededReport = "overseer report (seeded)\n\nDONE\n  (none)\n\nIN PROGRESS\n  (none)\n\n" +
	"LEFT\n  (none)\n\nOPEN QUESTIONS\n  (none)\n\nhealth: GREEN\n"

// seedReport plants a report file at stamp, as a previous run would have left.
func (w *overseerWorld) seedReport(t *testing.T, stamp string) string {
	t.Helper()
	path := filepath.Join(townreport.ReportsDir(w.town), stamp+".md")
	writeOverseerFile(t, path, overseerSeededReport)
	return path
}

func (w *overseerWorld) run(t *testing.T) string {
	t.Helper()
	path, err := writeOverseerReport(w.town, 15*time.Minute, w.seams())
	if err != nil {
		t.Fatalf("writeOverseerReport: %v", err)
	}
	return path
}

func checkOverseerGolden(t *testing.T, name, got string) {
	t.Helper()
	golden := filepath.Join("testdata", name)
	if *updateOverseerGolden {
		writeOverseerFile(t, golden, got)
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("reading %s: %v", golden, err)
	}
	if got != string(want) {
		t.Fatalf("report differs from %s:\n--- got ---\n%s\n--- want ---\n%s", golden, got, want)
	}
}

// overseerEntries names what a run left in the reports directory, sorted, so a
// test says exactly that.
func overseerEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	return names
}

func readOverseerFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestOverseerReportQuarterMatchesGolden(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w.seedReport(t, "20261014T200000Z")

	path := w.run(t)
	if filepath.Base(path) != "20261014T201500Z.md" {
		t.Fatalf("report file = %q, want the slot's timestamp name", filepath.Base(path))
	}
	text := readOverseerFile(t, path)
	checkOverseerGolden(t, "overseer_report_quarter.md", text)
	if strings.Contains(text, "\nHOUR\n") {
		t.Errorf("a quarter-hour report carries the hour sections:\n%s", text)
	}
}

func TestOverseerReportHourAddsTheHourSections(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T21:02:10Z")
	w.seedReport(t, "20261014T204500Z")

	text := readOverseerFile(t, w.run(t))
	checkOverseerGolden(t, "overseer_report_hour.md", text)
	for _, want := range []string{"\nHOUR\n", "hour ending ", "\nlandings\n", "\nattention\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("hourly report is missing %q", want)
		}
	}
}

// The first report written after the clock crosses an hour carries the hour
// sections even when the :00 slot was missed, and the one after it does not.
func TestOverseerReportHourFollowsThePreviousReportNotTheMinute(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T21:20:00Z")
	w.seedReport(t, "20261014T204500Z")
	if text := readOverseerFile(t, w.run(t)); !strings.Contains(text, "\nHOUR\n") {
		t.Errorf("the first report of the 21:00 hour lacks the hour sections:\n%s", text)
	}

	w.now = overseerAt("2026-10-14T21:35:00Z")
	if text := readOverseerFile(t, w.run(t)); strings.Contains(text, "\nHOUR\n") {
		t.Errorf("the second report of the hour carries the hour sections:\n%s", text)
	}
}

func TestOverseerReportSecondRunInASlotWritesNothing(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:15:01Z")
	first := w.run(t)
	if first == "" {
		t.Fatal("the first run wrote nothing")
	}
	body := readOverseerFile(t, first)

	w.now = overseerAt("2026-10-14T20:29:59Z")
	if second := w.run(t); second != "" {
		t.Fatalf("a second run in the slot wrote %s", second)
	}
	if got := overseerEntries(t, townreport.ReportsDir(w.town)); !slices.Equal(got, []string{"20261014T201500Z.md", overseerPageName, overseerSidecarName, overseerLatestName}) {
		t.Errorf("reports dir holds %q, want the one report, the daily files, the latest.md copy and no leftover temp file", got)
	}
	if readOverseerFile(t, first) != body {
		t.Error("the slot's report was rewritten")
	}

	w.now = overseerAt("2026-10-14T20:30:00Z")
	if next := w.run(t); filepath.Base(next) != "20261014T203000Z.md" {
		t.Errorf("the next slot's report = %q", next)
	}
}

// A report the patrol did not write, or one stamped past the slot, is never
// replaced or followed by an older one.
func TestOverseerReportNeverReplacesAnExistingFile(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:00Z")
	slotFile := w.seedReport(t, "20261014T201500Z")
	if path := w.run(t); path != "" {
		t.Errorf("wrote %s over the slot's existing report", path)
	}
	if got := readOverseerFile(t, slotFile); got != overseerSeededReport {
		t.Errorf("existing report now reads %q", got)
	}

	w2 := newOverseerWorld(t, "2026-10-14T20:17:00Z")
	w2.seedReport(t, "20261014T203000Z")
	if path, _ := writeOverseerReport(w2.town, 15*time.Minute, w2.seams()); path != "" {
		t.Errorf("wrote %s although a later report exists", path)
	}
}

// A report file named for an instant the clock has not reached holds the
// patrol off, and the run says so instead of returning empty and silent.
func TestWriteOverseerReportFutureFileStillWrites(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:00Z")
	future := w.seedReport(t, "20261014T230000Z")

	path, err := writeOverseerReport(w.town, 15*time.Minute, w.seams())
	if path != "" {
		t.Errorf("wrote %s under a future-dated report", path)
	}
	if err == nil || !strings.Contains(err.Error(), "20261014T230000Z") || !strings.Contains(err.Error(), "dated after now") {
		t.Errorf("err = %v, want it to name the future-dated report", err)
	}
	if got := readOverseerFile(t, future); got != overseerSeededReport {
		t.Errorf("the future-dated report was changed to %q", got)
	}

	// A report for the slot the clock is in is covered, not a future one.
	w.now = overseerAt("2026-10-14T23:05:00Z")
	if path, err := writeOverseerReport(w.town, 15*time.Minute, w.seams()); path != "" || err != nil {
		t.Errorf("run in the covered slot = %q, %v, want nothing and no error", path, err)
	}
}

func TestOverseerReportTickEveryFiresSeveralTimesASlot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ interval, want time.Duration }{
		{15 * time.Minute, 225 * time.Second},
		{time.Hour, 15 * time.Minute},
		{3 * time.Second, 3 * time.Second},
	} {
		if got := overseerReportTickEvery(tc.interval); got != tc.want {
			t.Errorf("overseerReportTickEvery(%v) = %v, want %v", tc.interval, got, tc.want)
		}
	}
}

func TestOverseerReportFailingSourcesAreOneLineEach(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w.seedReport(t, "20261014T200000Z")
	w.seats = func() ([]townreport.SeatWork, error) { return nil, errors.New("tmux is down") }
	w.left = func() (townreport.DispatchLeft, error) {
		return townreport.DispatchLeft{}, errors.New("gt spec dispatch: exit 1")
	}
	w.health = func() (string, error) { return "", errors.New("health file missing") }
	delete(w.stores, "hq")

	path := w.run(t)
	if path == "" {
		t.Fatal("no report was written although only sources failed")
	}
	text := readOverseerFile(t, path)
	for _, want := range []string{
		"IN PROGRESS\n  unavailable (tmux is down)\n",
		"LEFT\n  unavailable (gt spec dispatch: exit 1)\n",
		"OPEN QUESTIONS\n  unavailable (no beads directory for hq)\n",
		"health: unavailable (health file missing)\n",
		"gt-done1  Add the thing  gastown",
		"unavailable (hq: no beads directory for hq)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report is missing %q:\n%s", want, text)
		}
	}
	if n := strings.Count(text, "unavailable ("); n != 5 {
		t.Errorf("report has %d unavailable lines, want one per failed source (5):\n%s", n, text)
	}
}

// A digest refreshes latest.md from the same text, so a reader that takes the
// newest report by name gets the newest one and not whatever a human wrote
// there last.
func TestOverseerReportDigestRefreshesLatestCopy(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w.seedReport(t, "20261014T200000Z")
	dir := townreport.ReportsDir(w.town)
	copyPath := filepath.Join(dir, overseerLatestName)
	writeOverseerFile(t, copyPath, "the 10-15 copy\n")
	held, err := os.Open(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	text := readOverseerFile(t, w.run(t))
	if got := readOverseerFile(t, copyPath); got != text {
		t.Errorf("latest.md holds\n%s\nwant the report it copies\n%s", got, text)
	}
	// The copy is replaced, not written through: a reader that opened the old
	// one keeps it whole, which is what the temp file and the rename buy.
	old, err := io.ReadAll(held)
	if err != nil {
		t.Fatal(err)
	}
	if string(old) != "the 10-15 copy\n" {
		t.Errorf("a reader holding the old copy now sees %q, want the text it opened", old)
	}
	before, err := held.Stat()
	if err != nil {
		t.Fatal(err)
	}
	now, err := os.Stat(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, now) {
		t.Error("latest.md was written in place, so a reader can catch it half-written")
	}
	if got := overseerEntries(t, dir); !slices.Equal(got, []string{"20261014T200000Z.md", "20261014T201500Z.md", overseerPageName, overseerSidecarName, overseerLatestName}) {
		t.Errorf("reports dir holds %q, want the two reports, the daily files, the copy and no leftover temp file", got)
	}
}

// latest.md is a copy, not a report: a directory holding only it has no report,
// so the run writes the slot's report with a first report's window, and the
// previous-report lookup still reads the digests around it.
func TestOverseerReportLatestCopyIsNotAReport(t *testing.T) {
	t.Parallel()
	if overseerReportNameRe.MatchString(overseerLatestName) {
		t.Fatalf("overseerReportNameRe matches %s, so the lister reads the copy as a digest", overseerLatestName)
	}
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	dir := townreport.ReportsDir(w.town)
	writeOverseerFile(t, filepath.Join(dir, overseerLatestName), "the 10-15 copy\n")

	if prev, newest, err := overseerReportPrevious(dir, overseerAt("2026-10-14T20:15:00Z")); err != nil || !prev.IsZero() || !newest.IsZero() {
		t.Errorf("overseerReportPrevious over a directory holding only %s = %v, %v, %v; want no reports", overseerLatestName, prev, newest, err)
	}
	text := readOverseerFile(t, w.run(t))
	if !strings.Contains(text, "covers 2026-10-14T20:00:00Z to 2026-10-14T20:15:00Z") {
		t.Errorf("the copy stood in for a previous report:\n%s", text)
	}

	// The copy sits beside the new digest and bounds nothing: the next slot's
	// previous report is the digest.
	w.now = overseerAt("2026-10-14T20:32:00Z")
	next := readOverseerFile(t, w.run(t))
	if !strings.Contains(next, "covers 2026-10-14T20:15:00Z to 2026-10-14T20:30:00Z") {
		t.Errorf("the copy was read as the previous report:\n%s", next)
	}
}

// A latest.md the run cannot replace is logged, and the slot's report stands:
// the copy is for a reader by hand, the report is the record.
func TestOverseerReportLatestCopyFailureIsLogged(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w.seedReport(t, "20261014T200000Z")
	var logs []string
	w.logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	dir := townreport.ReportsDir(w.town)
	// A directory where the copy goes: the rename cannot replace it.
	if err := os.MkdirAll(filepath.Join(dir, overseerLatestName), 0o755); err != nil {
		t.Fatal(err)
	}

	path := w.run(t)
	if path == "" {
		t.Fatal("no report was written although only the copy failed")
	}
	if text := readOverseerFile(t, path); !strings.Contains(text, "overseer report 2026-10-14T20:15:00Z") {
		t.Errorf("the report is not the slot's digest:\n%s", text)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], overseerLatestName) {
		t.Errorf("logged %q, want one line naming %s", logs, overseerLatestName)
	}
	if fi, err := os.Stat(filepath.Join(dir, overseerLatestName)); err != nil || !fi.IsDir() {
		t.Errorf("stat of the copy = %v, %v; want the directory the run could not replace", fi, err)
	}
	if got := overseerEntries(t, dir); !slices.Equal(got, []string{"20261014T200000Z.md", "20261014T201500Z.md", overseerPageName, overseerSidecarName, overseerLatestName}) {
		t.Errorf("reports dir holds %q, want the reports, the daily files, the directory and no leftover temp file", got)
	}
}

// A report name the run finds taken is the one case the writer leaves without
// refreshing latest.md, and it says nothing: no report came from this run, so
// the copy keeps the text of the report that did, and the run is not a failed
// refresh to log.
func TestOverseerReportTakenNameKeepsTheLatestCopy(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	dir := townreport.ReportsDir(w.town)
	slotFile := w.seedReport(t, "20261014T201500Z")
	copyPath := filepath.Join(dir, overseerLatestName)
	writeOverseerFile(t, copyPath, "the 10-15 copy\n")
	var logs []string
	logf := func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }

	path, err := writeOverseerReportFile(w.town, dir, overseerAt("2026-10-14T20:15:00Z"), "the slot's text\n", logf)
	if path != "" || err != nil {
		t.Fatalf("writeOverseerReportFile over a taken report name = %q, %v; want nothing and no error", path, err)
	}
	if got := readOverseerFile(t, slotFile); got != overseerSeededReport {
		t.Errorf("the report in place now reads %q", got)
	}
	if got := readOverseerFile(t, copyPath); got != "the 10-15 copy\n" {
		t.Errorf("latest.md now reads %q, want the text the run left alone", got)
	}
	if len(logs) != 0 {
		t.Errorf("logged %q, want nothing: the refresh was skipped, not attempted and failed", logs)
	}
	if got := overseerEntries(t, dir); !slices.Equal(got, []string{"20261014T201500Z.md", overseerLatestName}) {
		t.Errorf("reports dir holds %q, want the report, the copy and no leftover temp file", got)
	}
}

// A nil logf is what a hand-built seam may carry, and the report holds: the
// patrol runs the report on its own goroutine, so a panic there over a copy
// nobody read is a patrol that stops reporting.
func TestOverseerReportMissingLoggerIsNotAPanic(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w.seedReport(t, "20261014T200000Z")
	// A directory where the copy goes: the rename cannot replace it, which is
	// the failure the missing logger is asked to report.
	if err := os.MkdirAll(filepath.Join(townreport.ReportsDir(w.town), overseerLatestName), 0o755); err != nil {
		t.Fatal(err)
	}
	w.logf = nil

	path := w.run(t)
	if path == "" {
		t.Fatal("no report was written although only the copy failed")
	}
	if text := readOverseerFile(t, path); !strings.Contains(text, "overseer report 2026-10-14T20:15:00Z") {
		t.Errorf("the report is not the slot's digest:\n%s", text)
	}
}

// The window DONE counts is the previous report to the slot, and the first
// report has a window of one interval.
func TestOverseerReportDoneCountsSincePreviousReport(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	text := readOverseerFile(t, w.run(t))
	if !strings.Contains(text, "covers 2026-10-14T20:00:00Z to 2026-10-14T20:15:00Z") {
		t.Errorf("first report's window is not one interval:\n%s", text)
	}

	w2 := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w2.seedReport(t, "20261014T194500Z")
	text = readOverseerFile(t, w2.run(t))
	if !strings.Contains(text, "gt-before") {
		t.Errorf("gt-before closed after the previous report (19:45) but is missing:\n%s", text)
	}
	if strings.Contains(text, "gt-after") {
		t.Errorf("gt-after closed after the slot and belongs to the next report:\n%s", text)
	}
}

func TestOverseerReportStaysUnderSixtyLines(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w.seedReport(t, "20261014T200000Z")
	for i := 0; i < 40; i++ {
		w.stores["gastown"].Seed(beads.Issue{ID: fmt.Sprintf("gt-bulk%02d", i), Title: "Bulk", Status: "closed", ClosedAt: "2026-10-14T20:05:00Z"})
		w.stores["hq"].Seed(beads.Issue{
			ID: fmt.Sprintf("hq-bulkq%02d", i), Title: "Q", Status: "open", Labels: []string{question.Label},
			CreatedAt: "2026-10-14T18:00:00Z", Description: "## Question\nq\n## Recommended answer\na\n",
		})
	}
	w.seats = func() ([]townreport.SeatWork, error) {
		var seats []townreport.SeatWork
		for i := 0; i < 30; i++ {
			seats = append(seats, townreport.SeatWork{Rig: "gastown", Polecat: fmt.Sprintf("p%02d", i), Bead: "gt-wip1"})
		}
		return seats, nil
	}
	w.left = func() (townreport.DispatchLeft, error) {
		var l townreport.DispatchLeft
		for i := 0; i < 30; i++ {
			l.Next = append(l.Next, townreport.DispatchRow{Bead: fmt.Sprintf("gt-n%02d", i), Rig: "gastown", Text: "would sling"})
			l.Held = append(l.Held, townreport.DispatchRow{Bead: fmt.Sprintf("gt-h%02d", i), Rig: "gastown", Text: "unshaped"})
		}
		return l, nil
	}
	text := readOverseerFile(t, w.run(t))
	if n := strings.Count(text, "\n"); n >= townreport.DigestMaxLines {
		t.Errorf("digest runs to %d lines, want under %d:\n%s", n, townreport.DigestMaxLines, text)
	}
	for _, want := range []string{"+30 more", "+20 more", "+24 more", "+36 more"} {
		if !strings.Contains(text, want) {
			t.Errorf("digest does not say what it left out (%q):\n%s", want, text)
		}
	}
}

// A bead with a sling in flight is that sling's, not the next tick's: the LEFT
// dry run runs with the same in-flight set the real tick does, so the bead is
// not listed as next and its seat is not counted free (gt-nosod).
func TestOverseerReportLeftPassesInFlight(t *testing.T) {
	t.Parallel()
	var args []string
	fake := newFakeCLI(func(a []string) cliReply {
		args = a
		// The dispatcher leaves an in-flight bead off its next list and counts
		// the seat as taken; without the flag it would offer both.
		if slices.Contains(a, "--in-flight") {
			return cliReply{stdout: string(wireOut(`{"roster": "claude-sonnet 1/2", "candidates": 0}`))}
		}
		return cliReply{stdout: string(wireOut(`{"roster": "claude-sonnet 0/2", "candidates": 1,
			"dispatched": [{"bead": "gt-a", "rig": "gastown", "line": "gt-a: would sling to gastown on claude-sonnet"}]}`))}
	})
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, ctx: t.Context(), logger: discardLogger, gtPath: "gt", execCmd: fake.run}
	d.specSlings.begin(specSlingFlight{Bead: "gt-a", Rig: "gastown", started: time.Now()})

	left, err := d.overseerReportLeft()
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Contains(args, "--dry-run") || !slices.Contains(args, "--in-flight") {
		t.Fatalf("dry run args = %v, want the tick's --in-flight and --dry-run", args)
	}
	if i := slices.Index(args, "--in-flight"); i+1 >= len(args) || !strings.Contains(args[i+1], `"gt-a"`) {
		t.Errorf("--in-flight = %v, want it to name gt-a", args)
	}
	if slices.ContainsFunc(left.Next, func(r townreport.DispatchRow) bool { return r.Bead == "gt-a" }) {
		t.Errorf("LEFT Next = %+v, want the in-flight bead left out", left.Next)
	}
}

// A set of running slings that cannot be written down fails the LEFT read; a
// dry run without --in-flight would list the running bead as next and count
// its seat free, the reading the flag exists to prevent (gt-nosod).
func TestOverseerReportLeftFailsWhenTheInFlightSetCannotBeWritten(t *testing.T) {
	t.Parallel()
	fake := newFakeCLI(func([]string) cliReply {
		return cliReply{stdout: string(wireOut(`{"roster": "claude-sonnet 0/2"}`))}
	})
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, ctx: t.Context(), logger: discardLogger, gtPath: "gt", execCmd: fake.run}
	// A year time.Time cannot marshal is the one way the in-flight payload
	// fails to write.
	d.specSlings.begin(specSlingFlight{Bead: "gt-a", Rig: "gastown", started: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)})

	if _, err := d.overseerReportLeft(); err == nil {
		t.Fatal("overseerReportLeft returned no error for an in-flight set that cannot be written")
	}
	if got := fake.argvs("spec", "dispatch"); len(got) != 0 {
		t.Errorf("dry runs = %v, want none without the flag", got)
	}
}

func TestOverseerReportLeftSortsTheDryRun(t *testing.T) {
	t.Parallel()
	left, err := overseerReportLeftFrom(specDispatchTickReport{
		Dispatched: []specDispatchTickEntry{{Bead: "gt-a", Rig: "r", Line: "gt-a: would sling to r on x (y)"}},
		Skipped: []specDispatchTickEntry{
			{Bead: "gt-b", Rig: "r", Line: "gt-b: no seat: claude 2/2"},
			{Bead: "gt-c", Rig: "r", Line: "gt-c: unshaped: missing ## Gate"},
			{Bead: "gt-d", Rig: "r", Line: "gt-d: clean, per-tick limit 1 reached"},
		},
		Refused: []specDispatchTickEntry{{Bead: "gt-e", Rig: "r", Line: "gt-e: refused by lint"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var next, held []string
	for _, r := range left.Next {
		next = append(next, r.Bead)
	}
	for _, r := range left.Held {
		held = append(held, r.Bead+" "+r.Text)
	}
	if got := strings.Join(next, ","); got != "gt-a,gt-b,gt-d" {
		t.Errorf("next = %s, want the would-sling bead then the clean ones waiting on a seat", got)
	}
	if got := strings.Join(held, "|"); got != "gt-c unshaped: missing ## Gate|gt-e refused: refused by lint" {
		t.Errorf("held = %s", got)
	}
	if held, err := overseerReportLeftFrom(specDispatchTickReport{Hold: "operator hold"}); err != nil || held.Hold != "operator hold" {
		t.Errorf("hold = %q, err = %v", held.Hold, err)
	}
}

// A dry run that exits 0 with Errors set (an unreadable roster, a failed board
// read) decided nothing about the beads it could not read, so LEFT reads as
// unavailable rather than as an empty queue.
func TestOverseerReportLeftDryRunErrors(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w.left = func() (townreport.DispatchLeft, error) {
		return overseerReportLeftFrom(specDispatchTickReport{Errors: []string{"roster unreadable", "gastown: board read failed"}})
	}
	slot := overseerAt("2026-10-14T20:15:00Z")
	text := w.seams().digest(slot, slot.Add(-15*time.Minute)).Render()

	want := "LEFT\n  unavailable (dispatch dry run reported errors: roster unreadable (+1 more))\n"
	if !strings.Contains(text, want) {
		t.Errorf("LEFT does not say the dry run failed (want %q):\n%s", want, text)
	}
	if strings.Contains(text, "LEFT\n  (none)") {
		t.Errorf("LEFT reads as an empty queue:\n%s", text)
	}
}

// A dry run that decided some beads and failed to read another keeps the
// decided rows and says how many errors it carried; only a run that decided
// nothing is unavailable.
func TestOverseerReportLeftPartialErrorsKeepRows(t *testing.T) {
	t.Parallel()
	left, err := overseerReportLeftFrom(specDispatchTickReport{
		Dispatched: []specDispatchTickEntry{{Bead: "gt-a", Rig: "r", Line: "gt-a: would sling to r on x (y)"}},
		Skipped:    []specDispatchTickEntry{{Bead: "gt-c", Rig: "r", Line: "gt-c: unshaped: missing ## Gate"}},
		Errors:     []string{"gt-z: bd show timed out"},
	})
	if err != nil {
		t.Fatalf("a partial failure made LEFT unavailable: %v", err)
	}
	if len(left.Next) != 1 || len(left.Held) != 1 || left.Errors != 1 {
		t.Fatalf("left = %+v, want one next, one held and one error", left)
	}

	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w.left = func() (townreport.DispatchLeft, error) { return left, nil }
	slot := overseerAt("2026-10-14T20:15:00Z")
	text := w.seams().digest(slot, slot.Add(-15*time.Minute)).Render()
	for _, want := range []string{"next  gt-a", "held  gt-c", "reported 1 error(s)"} {
		if !strings.Contains(text, want) {
			t.Errorf("LEFT lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "unavailable (dispatch dry run") {
		t.Errorf("LEFT reads as unavailable:\n%s", text)
	}
}

// A bead pinned to an agent the pool has no seat for never gets one, so it is
// held, where a bead waiting on a full seat is next.
func TestOverseerReportLeftUnservablePinHeld(t *testing.T) {
	t.Parallel()
	left, err := overseerReportLeftFrom(specDispatchTickReport{
		Skipped: []specDispatchTickEntry{
			{Bead: "gt-p", Rig: "r", Line: "gt-p: no seat: pinned to claude-opus, which has no seat in the pool: claude 2/2"},
			{Bead: "gt-w", Rig: "r", Line: "gt-w: no seat: waiting for a claude seat: claude 2/2"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(left.Held) != 1 || left.Held[0].Bead != "gt-p" {
		t.Errorf("held = %+v, want the unservable pin", left.Held)
	}
	if len(left.Next) != 1 || left.Next[0].Bead != "gt-w" {
		t.Errorf("next = %+v, want the bead waiting on a full seat", left.Next)
	}
}

// A bead the dispatcher holds out with the spec-dispatch-failed label has no
// skip entry, only the LabeledFailed count. With it the only ready bead, LEFT
// must still say something is held, not "(none)".
func TestOverseerReportLeftLabeledFailed(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w.left = func() (townreport.DispatchLeft, error) {
		return overseerReportLeftFrom(specDispatchTickReport{LabeledFailed: 1})
	}
	slot := overseerAt("2026-10-14T20:15:00Z")
	text := w.seams().digest(slot, slot.Add(-15*time.Minute)).Render()

	want := "LEFT\n  held  1 by label " + constants.LabelSpecDispatchFailed
	if !strings.Contains(text, want) {
		t.Errorf("LEFT does not say how many beads the label holds (want %q):\n%s", want, text)
	}
	if strings.Contains(text, "LEFT\n  (none)") {
		t.Errorf("LEFT reads as an empty queue:\n%s", text)
	}
}

func TestOverseerReportPatrolIsOffUntilEnabled(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	if d.isPatrolActive("overseer_report") {
		t.Error("overseer_report is active with no config")
	}
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverseerReport: &OverseerReportConfig{}}}
	if d.isPatrolActive("overseer_report") {
		t.Error("overseer_report is active with enabled unset")
	}
	d.patrolConfig.Patrols.OverseerReport.Enabled = true
	if !d.isPatrolActive("overseer_report") {
		t.Error("overseer_report is off although enabled")
	}
	d.disabledPatrols = map[string]bool{"overseer_report": true}
	if d.isPatrolActive("overseer_report") {
		t.Error("the town's disabled_patrols list does not turn overseer_report off")
	}
}

func TestOverseerReportIntervalDefaultsToFifteenMinutes(t *testing.T) {
	t.Parallel()
	if got := overseerReportInterval(nil); got != 15*time.Minute {
		t.Errorf("default interval = %v", got)
	}
	cfg := &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverseerReport: &OverseerReportConfig{Enabled: true, IntervalStr: "5m"}}}
	if got := overseerReportInterval(cfg); got != 5*time.Minute {
		t.Errorf("configured interval = %v", got)
	}
	cfg.Patrols.OverseerReport.IntervalStr = "nonsense"
	if got := overseerReportInterval(cfg); got != 15*time.Minute {
		t.Errorf("bad interval = %v, want the default", got)
	}
}

// The ticker's trigger writes the slot's report on its own goroutine, once at
// a time, and only while the patrol is on.
func TestTriggerOverseerReport(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w.seedReport(t, "20261014T200000Z")
	d := &Daemon{
		config:              &Config{TownRoot: w.town},
		logger:              log.New(io.Discard, "", 0),
		overseerReportSeams: w.seams(),
	}

	slotFile := filepath.Join(townreport.ReportsDir(w.town), "20261014T201500Z.md")

	d.triggerOverseerReport()
	d.overseerReportCycles.Wait()
	if _, err := os.Stat(slotFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a disabled patrol wrote a report (stat err %v)", err)
	}

	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverseerReport: &OverseerReportConfig{Enabled: true}}}
	d.overseerReportRunning.Store(true)
	d.triggerOverseerReport()
	d.overseerReportCycles.Wait()
	if _, err := os.Stat(slotFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a second run started while one was running (stat err %v)", err)
	}
	d.overseerReportRunning.Store(false)
	d.triggerOverseerReport()
	d.overseerReportCycles.Wait()
	if d.overseerReportRunning.Load() {
		t.Fatal("the single-flight guard was not released")
	}
	if _, err := os.Stat(slotFile); err != nil {
		t.Fatalf("the enabled patrol wrote no report: %v", err)
	}
}

// TestTickWhileOffT4Overseer: the tick writes the slot's report only while
// overseer_report is on.
func TestTickWhileOffT4Overseer(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint("on=", on), func(t *testing.T) {
			t.Parallel()
			w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
			w.seedReport(t, "20261014T200000Z")
			cfg := &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverseerReport: &OverseerReportConfig{Enabled: on}}}
			d := &Daemon{config: &Config{TownRoot: w.town}, logger: log.New(io.Discard, "", 0), overseerReportSeams: w.seams(), patrolConfig: cfg}
			synctest.Test(t, func(t *testing.T) {
				d.triggerOverseerReport()
				synctest.Wait()
				_, err := os.Stat(filepath.Join(townreport.ReportsDir(w.town), "20261014T201500Z.md"))
				if (err == nil) != on {
					t.Errorf("slot report written = %v with overseer_report on=%v: %v", err == nil, on, err)
				}
			})
		})
	}
}

// A panic in the pass ends the pass, not the process: the patrol guard records
// it under patrol:overseer_report and releases the single-flight flag. The now
// seam panics before the pass does any I/O, so the test touches no disk or bd.
func TestPatrolGuardOverseerReportSurvivesAPanic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := &Daemon{
			config:       &Config{},
			logger:       log.New(io.Discard, "", 0),
			patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverseerReport: &OverseerReportConfig{Enabled: true}}},
			overseerReportSeams: &overseerReportSeams{
				now: func() time.Time { panic("now boom") },
			},
		}

		d.triggerOverseerReport()
		synctest.Wait()

		if d.overseerReportRunning.Load() {
			t.Error("overseerReportRunning is still true after the pass ended")
		}
		recs := d.heartbeatPanics.since(time.Time{})
		if len(recs) != 1 || recs[0].step != "patrol:overseer_report" || recs[0].value != "now boom" {
			t.Errorf("heartbeat panics = %+v, want one patrol:overseer_report record for the now panic", recs)
		}
	})
}

// The report's seat rows are dated from the bead's dispatch clock, the one the
// overrun guard judges: a bead a seat handed to a second seat is dated from its
// first sling, not from the sling that reached the seat holding it, and a seat
// holding no bead has no row (gt-tzbtf). The fixture stamps a seat actor
// because a sling by a seat is a handoff; a sling by a hand actor starts a new
// run (gt-m14shr).
func TestOverseerSeatWorkDatesTheBeadsDispatch(t *testing.T) {
	t.Parallel()
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0)}
	line := func(ts, typ, bead, target string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":%q,"actor":"gastown/polecats/capable","payload":{"bead":%q,"target":%q}}`, ts, typ, bead, target)
	}
	body := strings.Join([]string{
		line("2026-10-27T09:00:00Z", events.TypeSling, "gt-a", "gastown/polecats/capable"),
		line("2026-10-27T09:40:00Z", events.TypeSling, "gt-a", "gastown/polecats/rictus"),
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(d.config.TownRoot, events.EventsFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	seats := []overrunSeat{
		{Rig: "gastown", Polecat: "rictus", Bead: "gt-a"},
		{Rig: "gastown", Polecat: "capable", Bead: ""}, // holds no bead: no row
	}
	got := overseerSeatWork(seats, (&overrunSlungReader{d: d}).slungAt)

	if len(got) != 1 {
		t.Fatalf("seat rows = %+v, want the one seat holding a bead", got)
	}
	if want := overseerAt("2026-10-27T09:00:00Z"); !got[0].Since.Equal(want) {
		t.Errorf("row since = %v, want the bead's first dispatch %v, not the sling to rictus", got[0].Since, want)
	}
}

// staleCrewWorld is a world with one earlier report, so the run is not a first
// report and adds no hour sections, plus the stale crew source the test sets.
func staleCrewWorld(t *testing.T, list func() ([]crewfresh.Clone, error)) (*overseerWorld, *overseerReportSeams) {
	t.Helper()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w.seedReport(t, "20261014T200000Z")
	s := w.seams()
	s.staleCrew = list
	return w, s
}

// The stale crew section is off unless the patrol config turns it on, even when
// its source would list a stale clone.
func TestOverseerReportStaleCrewSectionOffByDefault(t *testing.T) {
	t.Parallel()
	stale := func() ([]crewfresh.Clone, error) {
		return []crewfresh.Clone{{Rig: "gastown", Dir: "old", Branch: "main", LastFetch: overseerAt("2026-10-12T20:00:00Z")}}, nil
	}
	w, s := staleCrewWorld(t, stale)
	path, err := writeOverseerReport(w.town, 15*time.Minute, s)
	if err != nil || path == "" {
		t.Fatalf("writeOverseerReport = %q, %v; want a report", path, err)
	}
	if text := readOverseerFile(t, path); strings.Contains(text, "STALE CREW CLONES") {
		t.Errorf("the report has the stale crew section with the option unset:\n%s", text)
	}
}

// With the option on, the section lists the stale clones oldest fetch first,
// never fetched first, and leaves out the one fetched within the day.
func TestOverseerReportStaleCrewSectionListsOldestFirst(t *testing.T) {
	t.Parallel()
	now := overseerAt("2026-10-14T20:17:33Z")
	list := func() ([]crewfresh.Clone, error) {
		return []crewfresh.Clone{
			{Path: "/t/gastown/crew/two-days", Rig: "gastown", Dir: "two-days", Branch: "main", LastFetch: now.Add(-50 * time.Hour), Behind: 4},
			{Path: "/t/gastown/crew/fresh", Rig: "gastown", Dir: "fresh", Branch: "main", LastFetch: now.Add(-time.Hour), Behind: 0},
			{Path: "/t/hq/crew/never", Rig: "hq", Dir: "never", Branch: "", Behind: 1},
			{Path: "/t/gastown/crew/three-days", Rig: "gastown", Dir: "three-days", Branch: "polecat/x", LastFetch: now.Add(-80 * time.Hour), Behind: 9},
		}, nil
	}
	w, s := staleCrewWorld(t, list)
	s.staleCrewOn = true
	path, err := writeOverseerReport(w.town, 15*time.Minute, s)
	if err != nil || path == "" {
		t.Fatalf("writeOverseerReport = %q, %v; want a report", path, err)
	}
	want := "\nSTALE CREW CLONES\n" +
		"  hq/never  detached  never  1 behind origin/main\n" +
		"  gastown/three-days  polecat/x  fetched 80h ago  9 behind origin/main\n" +
		"  gastown/two-days  main  fetched 50h ago  4 behind origin/main\n"
	if text := readOverseerFile(t, path); !strings.HasSuffix(text, want) {
		t.Errorf("stale crew section is wrong; want the tail\n%s\ngot\n%s", want, text)
	}
}

// A source that cannot list the clones costs the section one line naming the
// reason, never an empty section that would read as every clone being fresh.
func TestOverseerReportStaleCrewSectionSourceFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		list func() ([]crewfresh.Clone, error)
		want string
	}{
		{
			name: "source errors",
			list: func() ([]crewfresh.Clone, error) { return nil, errors.New("crew directory unreadable") },
			want: "unavailable (crew directory unreadable)",
		},
		{
			name: "no source is wired",
			list: nil,
			want: "unavailable (no crew clone source is wired)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, s := staleCrewWorld(t, tc.list)
			s.staleCrewOn = true
			path, err := writeOverseerReport(w.town, 15*time.Minute, s)
			if err != nil || path == "" {
				t.Fatalf("writeOverseerReport = %q, %v; want a report", path, err)
			}
			want := "\nSTALE CREW CLONES\n  " + tc.want + "\n"
			if text := readOverseerFile(t, path); !strings.HasSuffix(text, want) {
				t.Errorf("section tail = %q, want %q", text, want)
			}
		})
	}
}

// A clone that could not be read is listed with its reason whatever its fetch
// time, and the section keeps ten rows and says how many it left out.
func TestOverseerReportStaleCrewSectionRowsAndUnreadable(t *testing.T) {
	t.Parallel()
	list := func() ([]crewfresh.Clone, error) {
		cs := []crewfresh.Clone{{Path: "/t/gastown/crew/a-broken", Rig: "gastown", Dir: "a-broken", Err: "FETCH_HEAD could not be read"}}
		for i := 0; i < 12; i++ {
			dir := fmt.Sprintf("c%02d", i)
			cs = append(cs, crewfresh.Clone{Path: "/t/gastown/crew/" + dir, Rig: "gastown", Dir: dir, Branch: "main"})
		}
		return cs, nil
	}
	w, s := staleCrewWorld(t, list)
	s.staleCrewOn = true
	path, err := writeOverseerReport(w.town, 15*time.Minute, s)
	if err != nil || path == "" {
		t.Fatalf("writeOverseerReport = %q, %v; want a report", path, err)
	}
	want := "\nSTALE CREW CLONES\n" +
		"  gastown/a-broken  unreadable (FETCH_HEAD could not be read)\n"
	for i := 0; i < 9; i++ {
		want += fmt.Sprintf("  gastown/c%02d  main  never  0 behind origin/main\n", i)
	}
	want += "  +3 more\n"
	if text := readOverseerFile(t, path); !strings.HasSuffix(text, want) {
		t.Errorf("section tail = %q, want %q", text, want)
	}
}

// The production seams read the option from the patrol config, and an unset or
// false option leaves the section off. The crew clone source is wired in every
// case: an empty town lists no clones and no error, so an option turned on
// reads "(none)", never "unavailable".
func TestOverseerReportStaleCrewOptionReachesTheSeam(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cfg  *DaemonPatrolConfig
		want bool
	}{
		{name: "no patrol config", cfg: nil, want: false},
		{name: "no overseer_report entry", cfg: &DaemonPatrolConfig{Patrols: &PatrolsConfig{}}, want: false},
		{name: "stale_crew unset", cfg: &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverseerReport: &OverseerReportConfig{Enabled: true}}}, want: false},
		{name: "stale_crew on", cfg: &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverseerReport: &OverseerReportConfig{Enabled: true, StaleCrew: true}}}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: discardLogger, patrolConfig: tc.cfg}
			s := d.overseerReportProdSeams()
			if s.staleCrewOn != tc.want {
				t.Errorf("staleCrewOn = %v, want %v", s.staleCrewOn, tc.want)
			}
			if s.staleCrew == nil {
				t.Fatal("staleCrew is nil: the production seam has no crew clone source")
			}
			if clones, err := s.staleCrew(); err != nil || len(clones) != 0 {
				t.Errorf("staleCrew() = %v, %v; want no clones and no error for an empty town", clones, err)
			}
		})
	}
}

// A run publishes the daily.json and daily.html the dashboard's Reports panel
// reads, and the reader shows the overseer's row as fresh with the digest's
// open questions in it (gt-ag7u0c).
func TestOverseerReportWritesTheDailyFilesTheDashboardReads(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w.seedReport(t, "20261014T200000Z")
	w.run(t)

	runtimeDir := filepath.Join(w.town, ".runtime")
	reader := dashboard.NewBirdReportsReader(runtimeDir)
	var got *dashboard.BirdReport
	rows := reader.Read(w.now)
	for i := range rows {
		if rows[i].Bird == "overseer" {
			got = &rows[i]
		}
	}
	if got == nil {
		t.Fatalf("the dashboard reads %d rows and none is the overseer", len(rows))
	}
	if got.State != dashboard.BirdReportFresh {
		t.Fatalf("overseer row state = %q (%s), want fresh", got.State, got.Note)
	}
	if want := overseerAt("2026-10-14T20:15:00Z"); !got.Written.Equal(want) {
		t.Errorf("overseer written = %v, want the slot %v", got.Written, want)
	}
	if !got.NeedsOperator {
		t.Error("needs_operator = false, want true: the digest lists open questions")
	}
	if got.Decisions != 2 || len(got.DecisionItems) != 2 {
		t.Fatalf("overseer row has decisions=%d items=%d, want 2 and 2", got.Decisions, len(got.DecisionItems))
	}
	if q := got.DecisionItems[0].Question; !strings.Contains(q, "hq-q1") || !strings.Contains(q, "gt-hold1") {
		t.Errorf("first decision item = %q, want the digest's hq-q1 row with the work it holds", q)
	}
	for _, want := range []string{"2 done", "2 open questions", "Health: GREEN tick 12s ago"} {
		if !strings.Contains(got.Summary, want) {
			t.Errorf("summary = %q, want it to carry %q", got.Summary, want)
		}
	}
	if !got.HasPage {
		t.Error("has_page = false, want the daily.html the run wrote")
	}

	page, err := reader.ReadPage("overseer", overseerPageName)
	if err != nil {
		t.Fatalf("reading the daily page: %v", err)
	}
	for _, want := range []string{"<title>Overseer report 2026-10-14T20:15:00Z</title>", "OPEN QUESTIONS", "hq-q1"} {
		if !strings.Contains(string(page), want) {
			t.Errorf("daily.html is missing %q:\n%s", want, page)
		}
	}
}

// A digest line is bead text, and the daily page is the one place it becomes
// HTML: a script tag, an ampersand and a quote in the text reach daily.html in
// their escaped forms, so a bead title shows as text and no tag from it runs
// (gt-0ah143).
func TestOverseerReportDailyPageEscapesTheDigestText(t *testing.T) {
	t.Parallel()
	text := "OPEN QUESTIONS\n  <script>alert(\"hq-q1 & gt-hold1\")</script>\n"
	page := string(overseerDailyPage("Overseer report 2026-10-14T20:15:00Z", text))

	for _, want := range []string{"&lt;script&gt;", "&lt;/script&gt;", "&amp;", "&#34;"} {
		if !strings.Contains(page, want) {
			t.Errorf("daily.html is missing %q, want the digest text escaped:\n%s", want, page)
		}
	}
	if strings.Contains(page, "<script>") || strings.Contains(page, "</script>") {
		t.Errorf("daily.html carries the digest's script tag unescaped:\n%s", page)
	}
}

// The daily files are replaced by a rename, so a reader holding the old one
// keeps it whole and the new one is a different file.
func TestOverseerReportDailyFilesAreReplacedAtomically(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	dir := townreport.ReportsDir(w.town)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldText := map[string]string{
		overseerSidecarName: `{"bird":"overseer","written_at":"2026-10-14T20:00:00Z"}`,
		overseerPageName:    "<!doctype html><title>the previous page</title>\n",
	}
	held := map[string]*os.File{}
	before := map[string]os.FileInfo{}
	for name, body := range oldText {
		path := filepath.Join(dir, name)
		writeOverseerFile(t, path, body)
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		held[name], before[name] = f, fi
	}

	w.run(t)

	for name := range oldText {
		raw, err := io.ReadAll(held[name])
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != oldText[name] {
			t.Errorf("a reader holding the old %s now sees %q, want the text it opened", name, raw)
		}
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if os.SameFile(before[name], fi) {
			t.Errorf("%s was written in place, so a reader can catch it half-written", name)
		}
	}
}

// A symlinked daily.json or daily.html is refused, never followed or replaced:
// the dashboard reads no symlink, so the run says what is wrong instead of
// publishing a row no reader shows.
func TestOverseerReportDailyWriteRefusesSymlinkedTarget(t *testing.T) {
	t.Parallel()
	for _, name := range []string{overseerSidecarName, overseerPageName} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
			dir := townreport.ReportsDir(w.town)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(t.TempDir(), "outside")
			writeOverseerFile(t, outside, "kept\n")
			if err := os.Symlink(outside, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}

			_, err := writeOverseerReport(w.town, 15*time.Minute, w.seams())
			if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "symlink") {
				t.Fatalf("write = %v, want a refusal naming the symlinked %s", err, name)
			}
			if got := readOverseerFile(t, outside); got != "kept\n" {
				t.Errorf("the symlink's target now reads %q, want it untouched", got)
			}
			if fi, err := os.Lstat(filepath.Join(dir, name)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Errorf("lstat = %v, %v; want the symlink left in place", fi, err)
			}
		})
	}
}

// Each way creating the levels below the town root can fail names the level:
// a path that is not below the root at all, a level under a root that is not
// there, and a level below a plain file.
func TestWriteOverseerReportFileRefusesLevelsItCannotMake(t *testing.T) {
	t.Parallel()
	slot := overseerAt("2026-10-14T20:15:00Z")
	text := "overseer report 2026-10-14T20:15:00Z\n"

	t.Run("outside the town root", func(t *testing.T) {
		t.Parallel()
		base, outside := t.TempDir(), t.TempDir()
		dir := filepath.Join(outside, "overseer", "reports")
		_, err := writeOverseerReportFile(base, dir, slot, text, nil)
		if err == nil || !strings.Contains(err.Error(), "not below the town root") || !strings.Contains(err.Error(), base) {
			t.Fatalf("write = %v, want a refusal naming the town root", err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("the path outside the town root was created: %v", err)
		}
	})
	t.Run("under a town root that is not there", func(t *testing.T) {
		t.Parallel()
		base := filepath.Join(t.TempDir(), "gone")
		if err := os.Symlink(filepath.Join(t.TempDir(), "nowhere"), base); err != nil {
			t.Fatal(err)
		}
		_, err := writeOverseerReportFile(base, filepath.Join(base, "overseer", "reports"), slot, text, nil)
		if err == nil || !strings.Contains(err.Error(), "creating") || !strings.Contains(err.Error(), base) {
			t.Fatalf("write = %v, want the create failure naming the level", err)
		}
	})
	t.Run("below a plain file", func(t *testing.T) {
		t.Parallel()
		base := filepath.Join(t.TempDir(), "file")
		writeOverseerFile(t, base, "not a directory\n")
		_, err := writeOverseerReportFile(base, filepath.Join(base, "overseer", "reports"), slot, text, nil)
		if err == nil || !strings.Contains(err.Error(), "reading") || !strings.Contains(err.Error(), base) {
			t.Fatalf("write = %v, want the read failure naming the level", err)
		}
	})
}

// A symlinked level between the town root and the reports directory is
// refused, and nothing at all is created inside the link's target: the
// dashboard reads the reports only below real directories, so a page written
// through a link is one no row shows. A create that ran before the check would
// leave the reports directory in the target first.
func TestOverseerReportRefusesASymlinkedDirectory(t *testing.T) {
	t.Parallel()
	for _, level := range []string{".runtime", filepath.Join(".runtime", "overseer")} {
		t.Run(filepath.Base(level), func(t *testing.T) {
			t.Parallel()
			w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
			target := t.TempDir()
			link := filepath.Join(w.town, level)
			if err := os.RemoveAll(link); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}

			_, err := writeOverseerReport(w.town, 15*time.Minute, w.seams())
			if err == nil || !strings.Contains(err.Error(), "not a real directory") || !strings.Contains(err.Error(), "symlink") {
				t.Fatalf("write = %v, want a refusal naming the symlinked %s", err, level)
			}
			if entries, rerr := os.ReadDir(target); rerr != nil || len(entries) != 0 {
				t.Errorf("the symlink's target holds %d entries (%v), want nothing created through the link", len(entries), rerr)
			}
		})
	}
}

// A symlinked level below the town root is refused on a covered slot too: the
// repair of the daily files writes under the directory the link points at, so
// the levels are checked before the report directory is read, and nothing is
// created or replaced in the link's target.
func TestOverseerReportCoveredSlotRefusesASymlinkedLevel(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	w.seedReport(t, "20261014T201500Z")
	link := filepath.Join(w.town, ".runtime", "overseer")
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Rename(link, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	_, err := writeOverseerReport(w.town, 15*time.Minute, w.seams())
	if err == nil || !strings.Contains(err.Error(), "not a real directory") || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("write = %v, want a refusal naming the symlinked level", err)
	}
	for _, name := range []string{overseerSidecarName, overseerPageName} {
		if _, serr := os.Lstat(filepath.Join(target, "reports", name)); serr == nil {
			t.Errorf("%s was written through the symlink", name)
		}
	}
}

// A long open-questions list is cut to what the dashboard shows, and the
// sidecar says its list is shorter than its count, rather than pushing
// daily.json past the reader's cap: an oversize sidecar is refused there,
// which leaves the Birds row on the last summary instead of current.
func TestOverseerReportDailySidecarCutsALongQuestionList(t *testing.T) {
	t.Parallel()
	slot := overseerAt("2026-10-14T20:15:00Z")
	var b strings.Builder
	b.WriteString("overseer report 2026-10-14T20:15:00Z\n\nDONE\n  (none)\n\nIN PROGRESS\n  (none)\n\n" +
		"LEFT\n  (none)\n\nOPEN QUESTIONS\n")
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&b, "  hq-q%d  %s\n", i, strings.Repeat("held: work ", 30))
	}
	b.WriteString("\nhealth: GREEN\n")
	dir := filepath.Join(t.TempDir(), "overseer", "reports")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeOverseerDaily(dir, slot, b.String()); err != nil {
		t.Fatalf("writeOverseerDaily with 500 open questions = %v, want a sidecar cut to fit", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, overseerSidecarName))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > overseerSidecarMaxBytes {
		t.Fatalf("daily.json is %d bytes, over the %d the dashboard reads", len(raw), overseerSidecarMaxBytes)
	}
	var side struct {
		Decisions     int                     `json:"decisions"`
		Truncated     bool                    `json:"truncated"`
		DecisionItems []overseerDailyDecision `json:"decision_items"`
	}
	if err := json.Unmarshal(raw, &side); err != nil {
		t.Fatalf("daily.json: %v", err)
	}
	if side.Decisions != 500 {
		t.Errorf("decisions = %d, want the 500 open questions", side.Decisions)
	}
	if !side.Truncated {
		t.Error("truncated = false, want true: the list is shorter than the count")
	}
	if len(side.DecisionItems) != overseerSidecarDecisionItems {
		t.Errorf("decision_items = %d, want the cap of %d", len(side.DecisionItems), overseerSidecarDecisionItems)
	}
	for _, item := range side.DecisionItems {
		if n := len([]rune(item.Question)); n > overseerSidecarDecisionRunes {
			t.Errorf("an item is %d runes, over the cap of %d: %q", n, overseerSidecarDecisionRunes, item.Question)
		}
	}
	// The reader takes the sidecar it would have refused before, and the row
	// is the report's rather than an error.
	var row *dashboard.BirdReport
	rows := dashboard.NewBirdReportsReader(filepath.Dir(filepath.Dir(dir))).Read(slot)
	for i := range rows {
		if rows[i].Bird == "overseer" {
			row = &rows[i]
		}
	}
	if row == nil {
		t.Fatalf("the dashboard reads %d rows and none is the overseer", len(rows))
	}
	if row.State != dashboard.BirdReportFresh {
		t.Fatalf("overseer row state = %q (%s), want fresh", row.State, row.Note)
	}
	if row.Decisions != 500 {
		t.Errorf("row decisions = %d, want the sidecar's 500", row.Decisions)
	}
}

// A health line longer than the row shows is cut in the sidecar and said so,
// the same as the list: the summary is the fixed part of the file, and left
// whole it could push the sidecar over the cap on its own.
func TestOverseerReportDailySidecarCutsALongSummary(t *testing.T) {
	t.Parallel()
	slot := overseerAt("2026-10-14T20:15:00Z")
	text := "overseer report 2026-10-14T20:15:00Z\n\nDONE\n  (none)\n\nIN PROGRESS\n  (none)\n\n" +
		"LEFT\n  (none)\n\nOPEN QUESTIONS\n  (none)\n\nhealth: " + strings.Repeat("x", 3000) + "\n"
	dir := t.TempDir()
	if err := writeOverseerDaily(dir, slot, text); err != nil {
		t.Fatalf("writeOverseerDaily with a long health line = %v, want a sidecar cut to fit", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, overseerSidecarName))
	if err != nil {
		t.Fatal(err)
	}
	var side struct {
		Summary   string `json:"summary"`
		Truncated bool   `json:"truncated"`
	}
	if err := json.Unmarshal(raw, &side); err != nil {
		t.Fatalf("daily.json: %v", err)
	}
	if n := len([]rune(side.Summary)); n > overseerSidecarSummaryRunes {
		t.Errorf("summary is %d runes, over the cap of %d", n, overseerSidecarSummaryRunes)
	}
	if !side.Truncated {
		t.Error("truncated = false, want true: the summary was cut")
	}
}

// The caps bound runes, not bytes: text of characters JSON escapes is longer
// than its rune count, so items are dropped until the file fits rather than
// the run failing and the row going stale.
func TestOverseerReportDailySidecarDropsItemsWhenEscapingOverflowsTheCap(t *testing.T) {
	t.Parallel()
	slot := overseerAt("2026-10-14T20:15:00Z")
	escaped := strings.Repeat("<", 2*overseerSidecarDecisionRunes)
	var b strings.Builder
	b.WriteString("overseer report 2026-10-14T20:15:00Z\n\nDONE\n  (none)\n\nIN PROGRESS\n  (none)\n\n" +
		"LEFT\n  (none)\n\nOPEN QUESTIONS\n")
	for i := 0; i < overseerSidecarDecisionItems; i++ {
		fmt.Fprintf(&b, "  hq-q%d  %s\n", i, escaped)
	}
	b.WriteString("\nhealth: " + strings.Repeat("<", 2*overseerSidecarSummaryRunes) + "\n")
	dir := t.TempDir()
	if err := writeOverseerDaily(dir, slot, b.String()); err != nil {
		t.Fatalf("writeOverseerDaily with escaped text = %v, want a sidecar that still fits", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, overseerSidecarName))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > overseerSidecarMaxBytes {
		t.Fatalf("daily.json is %d bytes, over the %d the dashboard reads", len(raw), overseerSidecarMaxBytes)
	}
	var side struct {
		Truncated     bool                    `json:"truncated"`
		DecisionItems []overseerDailyDecision `json:"decision_items"`
	}
	if err := json.Unmarshal(raw, &side); err != nil {
		t.Fatalf("daily.json: %v", err)
	}
	if len(side.DecisionItems) >= overseerSidecarDecisionItems {
		t.Errorf("kept %d items, want fewer than %d: the escaped text alone is over the cap",
			len(side.DecisionItems), overseerSidecarDecisionItems)
	}
	if !side.Truncated {
		t.Error("truncated = false, want true: items were dropped")
	}
}

// The last-resort refusal: when the fixed text alone is over the cap there is
// no list left to cut, so the sidecar is refused rather than written for a
// reader that would not show it, and the daily writer reports it rather than
// leaving the directory half-written. Only a bird name far longer than any
// directory name can reach it.
func TestOverseerReportDailySidecarRefusesTextWithNoRoomForIt(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), strings.Repeat("b", overseerSidecarMaxBytes), "reports")
	err := writeOverseerDaily(dir, overseerAt("2026-10-14T20:15:00Z"), "overseer report\n\nhealth: GREEN\n")
	if err == nil || !strings.Contains(err.Error(), overseerSidecarName) || !strings.Contains(err.Error(), "KiB") {
		t.Fatalf("writeOverseerDaily with no room for the fixed text = %v, want a refusal naming %s", err, overseerSidecarName)
	}
}

// The daily writer reports what it could not put in place, so a run fails
// rather than leaving the dashboard on the previous files without a word.
func TestOverseerReportDailyWriteReportsFailures(t *testing.T) {
	t.Parallel()
	slot := overseerAt("2026-10-14T20:15:00Z")
	healthy := "overseer report 2026-10-14T20:15:00Z\n\nDONE\n  (none)\n\nhealth: GREEN\n"

	t.Run("missing directory", func(t *testing.T) {
		t.Parallel()
		if err := writeOverseerDaily(filepath.Join(t.TempDir(), "missing"), slot, healthy); err == nil {
			t.Fatal("write = nil, want an error for a directory that is not there")
		}
	})
	t.Run("page name taken by a directory", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, overseerPageName), 0o755); err != nil {
			t.Fatal(err)
		}
		err := writeOverseerDaily(dir, slot, healthy)
		if err == nil || !strings.Contains(err.Error(), overseerPageName) {
			t.Fatalf("write = %v, want an error naming the unlinkable %s", err, overseerPageName)
		}
	})
}

// A covered slot rebuilds the daily files only when their sidecar is not for
// the slot's report: one written for it is left alone, and one for another
// instant — older, or from a clock that ran ahead — is replaced from the
// report, so the row never sits at a sidecar the report does not describe.
func TestOverseerReportCoveredSlotKeepsOnlyTheReportsSidecar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		writtenAt string
		kept      bool
	}{
		{"written for the report", "2026-10-14T20:15:00Z", true},
		{"older than the report", "2026-10-14T20:00:00Z", false},
		{"ahead of the report", "2026-10-14T20:30:00Z", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
			dir := townreport.ReportsDir(w.town)
			w.seedReport(t, "20261014T201500Z")
			path := filepath.Join(dir, overseerSidecarName)
			before := fmt.Sprintf(`{"bird":"overseer","written_at":%q,"title":"kept"}`, tc.writtenAt)
			writeOverseerFile(t, path, before)
			// A sidecar is current only with its page beside it, as the writer leaves
			// the pair, so the page is there for the rows that keep the sidecar.
			writeOverseerFile(t, filepath.Join(dir, overseerPageName), "<html>the page</html>\n")

			if p, err := writeOverseerReport(w.town, 15*time.Minute, w.seams()); p != "" || err != nil {
				t.Fatalf("run = %q, %v; want no report and no error", p, err)
			}
			after := readOverseerFile(t, path)
			if tc.kept {
				if after != before {
					t.Errorf("daily.json now reads %q, want the sidecar for the report left alone", after)
				}
				return
			}
			var side struct {
				WrittenAt string `json:"written_at"`
			}
			if err := json.Unmarshal([]byte(after), &side); err != nil {
				t.Fatalf("daily.json: %v", err)
			}
			if want := "2026-10-14T20:15:00Z"; side.WrittenAt != want {
				t.Errorf("written_at = %q, want the report's slot %q", side.WrittenAt, want)
			}
		})
	}
}

// A run whose report was published but whose daily write then failed is
// repaired by the next run in the same slot, from the report's own text:
// otherwise the Birds row stays on the last sidecar until the next slot.
func TestOverseerReportRetryInTheSlotWritesTheDailyFiles(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	dir := townreport.ReportsDir(w.town)
	// A directory where the page goes fails the daily write after the report
	// is linked: the page is published first, and a rename onto a directory
	// is refused.
	if err := os.MkdirAll(filepath.Join(dir, overseerPageName), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := writeOverseerReport(w.town, 15*time.Minute, w.seams()); err == nil {
		t.Fatal("the first run = nil, want the daily write failure the page directory causes")
	}
	report := filepath.Join(dir, "20261014T201500Z.md")
	if _, err := os.Stat(report); err != nil {
		t.Fatalf("the report was not published before the daily write failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, overseerSidecarName)); !os.IsNotExist(err) {
		t.Fatalf("daily.json is there after the failed run: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, overseerPageName)); err != nil {
		t.Fatal(err)
	}

	// The retry lands in the same slot, so it writes no report of its own.
	w.now = overseerAt("2026-10-14T20:20:00Z")
	if path, err := writeOverseerReport(w.town, 15*time.Minute, w.seams()); path != "" || err != nil {
		t.Fatalf("the retry = %q, %v; want no report and no error", path, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, overseerSidecarName))
	if err != nil {
		t.Fatalf("the retry did not rebuild %s: %v", overseerSidecarName, err)
	}
	var side struct {
		WrittenAt string `json:"written_at"`
		Decisions int    `json:"decisions"`
	}
	if err := json.Unmarshal(raw, &side); err != nil {
		t.Fatalf("daily.json: %v", err)
	}
	if want := "2026-10-14T20:15:00Z"; side.WrittenAt != want {
		t.Errorf("written_at = %q, want the slot %q", side.WrittenAt, want)
	}
	// Two open questions are in the published report, so a sidecar that has
	// them was built from the report file and not from a fresh digest.
	if side.Decisions != 2 {
		t.Errorf("decisions = %d, want the published report's 2 open questions", side.Decisions)
	}
	if _, err := os.Stat(filepath.Join(dir, overseerPageName)); err != nil {
		t.Errorf("the retry did not write %s: %v", overseerPageName, err)
	}
}

// A report at the slot's name that the patrol did not write is not summarized
// into a clean-looking Birds row: the run refuses it and writes no daily
// files, so the operator sees the failure rather than a report of no work.
func TestOverseerReportRefusesToSummarizeAForeignReport(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	dir := townreport.ReportsDir(w.town)
	writeOverseerFile(t, filepath.Join(dir, "20261014T201500Z.md"), "a note a human left\n")

	path, err := writeOverseerReport(w.town, 15*time.Minute, w.seams())
	if path != "" {
		t.Errorf("wrote %s although the slot has a report", path)
	}
	if err == nil || !strings.Contains(err.Error(), "20261014T201500Z.md") || !strings.Contains(err.Error(), "none of the sections") {
		t.Fatalf("write = %v, want a refusal naming the report and the sections it lacks", err)
	}
	if _, err := os.Stat(filepath.Join(dir, overseerSidecarName)); !os.IsNotExist(err) {
		t.Errorf("daily.json is there after the refusal: %v", err)
	}
}

// A report at the slot's name that cannot be read is reported by name: the
// daily files are not built from a read that failed.
func TestOverseerReportCoveredSlotReportsAReportItCannotRead(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	dir := townreport.ReportsDir(w.town)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A report name that is a symlink to nothing: the lister sees the name and
	// the read fails.
	name := "20261014T201500Z.md"
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}

	path, err := writeOverseerReport(w.town, 15*time.Minute, w.seams())
	if path != "" {
		t.Errorf("wrote %s although the slot has a report", path)
	}
	if err == nil || !strings.Contains(err.Error(), name) {
		t.Fatalf("write = %v, want a refusal naming %s", err, name)
	}
	if _, err := os.Stat(filepath.Join(dir, overseerSidecarName)); !os.IsNotExist(err) {
		t.Errorf("daily.json is there after the failed read: %v", err)
	}
}

// A daily write that fails while repairing a covered slot is returned, so the
// run says the row is not current instead of leaving the failure to the slot.
func TestOverseerReportCoveredSlotReportsAFailedDailyWrite(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	dir := townreport.ReportsDir(w.town)
	w.seedReport(t, "20261014T201500Z")
	if err := os.MkdirAll(filepath.Join(dir, overseerPageName), 0o755); err != nil {
		t.Fatal(err)
	}

	path, err := writeOverseerReport(w.town, 15*time.Minute, w.seams())
	if path != "" {
		t.Errorf("wrote %s although the slot has a report", path)
	}
	if err == nil || !strings.Contains(err.Error(), overseerPageName) {
		t.Fatalf("write = %v, want the page write failure naming %s", err, overseerPageName)
	}
	if _, err := os.Stat(filepath.Join(dir, overseerSidecarName)); !os.IsNotExist(err) {
		t.Errorf("daily.json is there after the failed write: %v", err)
	}
}

// In a covered slot a daily file that is a symlink is not current, even when
// its target carries the slot's written_at: the dashboard reads no symlink,
// so taking it as current would report success over a row that stays stale.
// The run refuses the link and leaves the target as it was.
func TestOverseerReportCoveredSlotRefusesASymlinkedDailyFile(t *testing.T) {
	t.Parallel()
	const slot = "2026-10-14T20:15:00Z"
	for _, name := range []string{overseerSidecarName, overseerPageName} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
			dir := townreport.ReportsDir(w.town)
			w.seedReport(t, "20261014T201500Z")
			target := filepath.Join(t.TempDir(), "elsewhere")
			before := fmt.Sprintf(`{"bird":"overseer","written_at":%q,"title":"outside"}`, slot)
			writeOverseerFile(t, target, before)
			// The other daily file is a real one for the slot, so the link is the
			// only thing the check can refuse.
			if name == overseerSidecarName {
				writeOverseerFile(t, filepath.Join(dir, overseerPageName), "<html>the page</html>\n")
			} else {
				writeOverseerFile(t, filepath.Join(dir, overseerSidecarName), fmt.Sprintf(`{"bird":"overseer","written_at":%q}`, slot))
			}
			if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}

			path, err := writeOverseerReport(w.town, 15*time.Minute, w.seams())
			if path != "" {
				t.Errorf("wrote %s although the slot has a report", path)
			}
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("write = %v, want a refusal naming %s", err, name)
			}
			if got := readOverseerFile(t, target); got != before {
				t.Errorf("the link's target now reads %q, want it left as it was", got)
			}
			if fi, err := os.Lstat(filepath.Join(dir, name)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Errorf("%s is no longer a symlink: %v", name, err)
			}
		})
	}
}

// A covered slot whose sidecar is current but whose page is gone rebuilds the
// page: the row links to it, so a sidecar alone leaves the Reports panel
// with a dead page.
func TestOverseerReportCoveredSlotRebuildsAMissingPage(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	dir := townreport.ReportsDir(w.town)
	w.seedReport(t, "20261014T201500Z")
	sidecar := filepath.Join(dir, overseerSidecarName)
	writeOverseerFile(t, sidecar, `{"bird":"overseer","written_at":"2026-10-14T20:15:00Z","title":"kept"}`)

	if p, err := writeOverseerReport(w.town, 15*time.Minute, w.seams()); p != "" || err != nil {
		t.Fatalf("run = %q, %v; want no report and no error", p, err)
	}
	if _, err := os.Stat(filepath.Join(dir, overseerPageName)); err != nil {
		t.Errorf("the run did not write %s beside the current sidecar: %v", overseerPageName, err)
	}
	// The pair is rewritten together, so the kept title is gone from the sidecar.
	var side struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal([]byte(readOverseerFile(t, sidecar)), &side); err != nil {
		t.Fatalf("daily.json: %v", err)
	}
	if side.Title == "kept" {
		t.Errorf("daily.json still carries the kept title, so the pair was not rebuilt")
	}
}

// A question section the digest could not read is not a clean zero: the
// sidecar says the section was unavailable and asks for the operator, so a
// failed read never drains the row's decision list silently.
func TestOverseerReportDailySidecarMarksUnreadableQuestions(t *testing.T) {
	t.Parallel()
	w := newOverseerWorld(t, "2026-10-14T20:17:33Z")
	delete(w.stores, "hq")
	if path := w.run(t); path == "" {
		t.Fatal("no report was written although only the question source failed")
	}

	var side struct {
		NeedsOperator bool   `json:"needs_operator"`
		Decisions     int    `json:"decisions"`
		Summary       string `json:"summary"`
	}
	path := filepath.Join(townreport.ReportsDir(w.town), overseerSidecarName)
	if err := json.Unmarshal([]byte(readOverseerFile(t, path)), &side); err != nil {
		t.Fatalf("daily.json: %v", err)
	}
	if !side.NeedsOperator {
		t.Error("needs_operator = false, want true: the questions could not be read")
	}
	if side.Decisions != 0 {
		t.Errorf("decisions = %d, want 0: no question was read", side.Decisions)
	}
	for _, want := range []string{
		"open questions unavailable (no beads directory for hq)",
		"partly unreadable: DONE",
	} {
		if !strings.Contains(side.Summary, want) {
			t.Errorf("summary = %q, want it to name %q", side.Summary, want)
		}
	}
}
