package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode"
)

// The panel's clock: the fixture's generated_at is this instant, so an age in a
// test is the age the test meant.
var mangoNow = time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)

// mangoFixture writes a metrics directory holding panel.json, and returns its
// path. An empty panel writes no file, leaving the directory as it is.
func mangoFixture(t *testing.T, panel string) string {
	t.Helper()
	dir := t.TempDir()
	if panel != "" {
		if err := os.WriteFile(filepath.Join(dir, mangoPanelFile), []byte(panel), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// mangoPanelMap is a valid panel's fields around the targets given, for tests
// that add keys of their own beside them. The targets are written as the writer
// writes them; the reader ignores the key.
func mangoPanelMap(gen string, targets ...map[string]any) map[string]any {
	return map[string]any{
		"schema_version": mangoSchema,
		"generated_at":   gen,
		"items":          412,
		"snapshot_hours": 168,
		"targets":        targets,
	}
}

// mangoJSON marshals a panel map, failing the test on a value JSON cannot carry.
func mangoJSON(t *testing.T, p map[string]any) string {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// mangoPanelJSON builds a valid panel around the targets given, generated at
// gen, with one landing count and one snapshot-hour count.
func mangoPanelJSON(t *testing.T, gen string, targets ...map[string]any) string {
	t.Helper()
	return mangoJSON(t, mangoPanelMap(gen, targets...))
}

// mangoWeekRow is one week of the trend as the writer writes it.
func mangoWeekRow(week string, landings int, share float64) map[string]any {
	return map[string]any{"week": week, "landings": landings, "rejected_share": share}
}

// mangoEventRow is one regime event as the writer writes it.
func mangoEventRow(date, what string) map[string]any {
	return map[string]any{"date": date, "what": what}
}

// mangoTargetMap is one target as the writer writes it. The reader no longer
// reads the key, so a panel built around it exercises the ignore.
func mangoTargetMap(target string, positives int, verdict, box string) map[string]any {
	return map[string]any{
		"target": target, "positives": positives, "skipped": false, "best_box": box,
		"holdout_n": 96, "holdout_rate": 0.42, "baseline": 0.25, "verdict": verdict,
	}
}

// The panel the writer produces — the file in testdata, built from the plan's
// own example — reads fresh, with what the analysis covered.
func TestMangoReadsTheCollectedPanel(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(filepath.Join("testdata", "mango_panel.json"))
	if err != nil {
		t.Fatal(err)
	}
	m := ReadMango(mangoFixture(t, string(raw)), mangoNow)
	if m.State != MangoFresh || m.Note != "fresh" {
		t.Fatalf("state %q note %q, want %q fresh", m.State, m.Note, MangoFresh)
	}
	if m.GeneratedAt == nil || !m.GeneratedAt.Equal(mangoNow) {
		t.Errorf("generated_at %v, want %v", m.GeneratedAt, mangoNow)
	}
	if m.Items != 412 || m.SnapshotHours != 168 {
		t.Errorf("items %d snapshot hours %d, want 412 and 168", m.Items, m.SnapshotHours)
	}
}

// A panel that still carries a targets list reads without error, and the page
// payload carries no targets: the reader ignores a retired key rather than
// failing the panel over it or passing it through. The golden panel carries
// three targets and a minimal one carries a single target.
func TestReadMangoIgnoresTheRetiredTargetKeys(t *testing.T) {
	t.Parallel()

	golden, err := os.ReadFile(filepath.Join("testdata", "mango_panel.json"))
	if err != nil {
		t.Fatal(err)
	}
	minimal := mangoPanelJSON(t, mangoNow.Format(time.RFC3339),
		mangoTargetMap("manual_rescue", 37, "no-signal", "attempts in q3"))

	for _, tc := range []struct {
		name  string
		panel string
	}{
		{"the golden panel", string(golden)},
		{"a minimal panel with one target", minimal},
	} {
		m := ReadMango(mangoFixture(t, tc.panel), mangoNow)
		if m.State != MangoFresh {
			t.Errorf("%s: state %q note %q, want %q", tc.name, m.State, m.Note, MangoFresh)
			continue
		}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(b, &payload); err != nil {
			t.Fatal(err)
		}
		if got, ok := payload["targets"]; ok {
			t.Errorf("%s: the page payload still names targets: %v", tc.name, got)
		}
	}
}

// A panel that still carries the footer keys the reader no longer knows reads
// without error, and the page payload no longer names them: the reader ignores
// a retired key rather than failing the panel over it or passing it through.
func TestReadMangoIgnoresTheRetiredFooterKeys(t *testing.T) {
	t.Parallel()

	golden, err := os.ReadFile(filepath.Join("testdata", "mango_panel.json"))
	if err != nil {
		t.Fatal(err)
	}
	minimal := mangoPanelMap(mangoNow.Format(time.RFC3339),
		mangoTargetMap("manual_rescue", 37, "no-signal", "attempts in q3"))
	minimal["missing_columns"] = []string{"seat class"}
	minimal["train"] = map[string]any{"from": "2026-09-05", "to": "2026-10-17"}
	minimal["holdout"] = map[string]any{"from": "2026-10-17", "to": "2026-10-24"}
	minimal["train_eras"] = map[string]int{"pod": 209}
	minimal["holdout_eras"] = map[string]int{"pod": 90}

	for _, tc := range []struct {
		name  string
		panel string
	}{
		{"the golden panel", string(golden)},
		{"a panel of only the retired keys", mangoJSON(t, minimal)},
	} {
		m := ReadMango(mangoFixture(t, tc.panel), mangoNow)
		if m.State != MangoFresh {
			t.Errorf("%s: state %q note %q, want %q", tc.name, m.State, m.Note, MangoFresh)
			continue
		}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(b, &payload); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"counts", "missing_columns", "train", "holdout", "train_eras", "holdout_eras"} {
			if _, ok := payload[key]; ok {
				t.Errorf("%s: the payload still names the retired %q: %s", tc.name, key, b)
			}
		}
	}
}

// A panel generated within the last 36 hours is fresh, one older than that is
// stale: the analysis is rebuilt daily, so a day and a half is when its absence
// is news.
func TestMangoReadsAFreshOrStalePanel(t *testing.T) {
	t.Parallel()

	panel := func(age time.Duration) string {
		return mangoPanelJSON(t, mangoNow.Add(-age).Format(time.RFC3339),
			mangoTargetMap("manual_rescue", 37, "no-signal", "attempts in q3..q4"))
	}
	for _, tc := range []struct {
		age  time.Duration
		want string
	}{
		{time.Minute, MangoFresh},
		{35 * time.Hour, MangoFresh},
		{mangoStale, MangoFresh},
		{mangoStale + time.Minute, MangoStale},
		{37 * time.Hour, MangoStale},
		{10 * 24 * time.Hour, MangoStale},
	} {
		m := ReadMango(mangoFixture(t, panel(tc.age)), mangoNow)
		if m.State != tc.want {
			t.Errorf("a panel %v old reads %q, want %q", tc.age, m.State, tc.want)
		}
		if m.State == MangoStale && m.Note != "stale" {
			t.Errorf("a stale panel notes %q", m.Note)
		}
	}
}

// Every input the panel cannot use is a named state rather than a blank pane or
// a crash: no directory, no panel yet, a panel too big to be the writer's, one
// that is not JSON, one from a schema this panel does not know, and one with no
// usable generated_at.
func TestMangoNamesEveryStateItCannotRead(t *testing.T) {
	t.Parallel()

	valid := mangoPanelJSON(t, mangoNow.Format(time.RFC3339), mangoTargetMap("manual_rescue", 37, "no-signal", "attempts in q3"))
	oversize := mangoFixture(t, `{"schema_version":1,"generated_at":"2026-10-24T12:00:00Z","targets":[],"pad":"`+strings.Repeat("x", mangoPanelMaxBytes)+`"}`)
	noDir := filepath.Join(t.TempDir(), "gone")

	for _, tc := range []struct {
		name  string
		dir   string
		state string
		note  string
	}{
		{"no directory", noDir, MangoMissing, mangoNoPanel},
		{"directory with no panel", mangoFixture(t, ""), MangoMissing, mangoNoPanel},
		{"oversize panel", oversize, MangoError, mangoOversize},
		{"panel that is not JSON", mangoFixture(t, "{not json"), MangoError, "the panel is not valid JSON"},
		{"unknown schema", mangoFixture(t, `{"schema_version":7,"generated_at":"2026-10-24T12:00:00Z","targets":[]}`), MangoError, "unknown schema version 7"},
		{"no generated_at", mangoFixture(t, `{"schema_version":1,"targets":[]}`), MangoError, "the panel has no generated_at timestamp"},
		{"generated_at that is not a time", mangoFixture(t, mangoPanelJSON(t, "yesterday")), MangoError, "the panel has no generated_at timestamp"},
	} {
		m := ReadMango(tc.dir, mangoNow)
		if m.State != tc.state || m.Note != tc.note {
			t.Errorf("%s: state %q note %q, want %q %q", tc.name, m.State, m.Note, tc.state, tc.note)
		}
		// Nothing the reader rejected reaches the page's fields: a state it
		// cannot read carries no coverage from the file it could not use.
		if m.GeneratedAt != nil || m.Items != 0 || m.SnapshotHours != 0 {
			t.Errorf("%s: an unread state carries panel data: %+v", tc.name, m)
		}
	}

	// The valid panel this test built is the one the other states are compared
	// against, so a reader that rejected everything would not pass as strict.
	if m := ReadMango(mangoFixture(t, valid), mangoNow); m.State != MangoFresh {
		t.Errorf("the valid panel reads %q note %q", m.State, m.Note)
	}
}

// The size cap is checked from the file's stat before its bytes are parsed. The
// fixture is bigger than the cap and is not JSON either, so the answer names the
// cap only if the size was read before the bytes were parsed; the file is
// readable by every user, so the answer does not depend on who runs the test.
func TestMangoRefusesAnOversizePanelBeforeParsingIt(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, mangoPanelFile)
	if err := os.WriteFile(path, []byte(strings.Repeat("x", mangoPanelMaxBytes+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	m := ReadMango(dir, mangoNow)
	if m.State != MangoError || m.Note != mangoOversize {
		t.Errorf("state %q note %q, want %q %q", m.State, m.Note, MangoError, mangoOversize)
	}
}

// A read opens the panel for reading only: a read-only file reads, and the
// directory is the same afterwards — no rewrite, no temp file.
func TestMangoOpensThePanelForReadingOnly(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(filepath.Join("testdata", "mango_panel.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := mangoFixture(t, string(raw))
	path := filepath.Join(dir, mangoPanelFile)
	// A write-mode open of a 0444 file is refused for any user but root, so an
	// implementation that opened the panel to write it would fail here.
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}

	m := ReadMango(dir, mangoNow) // fresh
	ReadMango(dir, mangoNow.Add(48*time.Hour))
	if m.State != MangoFresh {
		t.Fatalf("a read-only panel reads %q note %q", m.State, m.Note)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(raw) {
		t.Error("a read changed the panel's bytes")
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o444 {
		t.Errorf("a read changed the panel's mode to %v", fi.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != mangoPanelFile {
		t.Errorf("a read left the metrics directory different: %v", entries)
	}
}

// A panel path that is not a regular file is an error state rather than a file
// read: a symlink named like the panel is refused, not followed, the way cloud.go
// refuses a link named like the patrol's report.
func TestMangoRefusesANonRegularPanel(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "elsewhere.json"), []byte(mangoPanelJSON(t, mangoNow.Format(time.RFC3339))), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "elsewhere.json"), filepath.Join(dir, mangoPanelFile)); err != nil {
		t.Fatal(err)
	}
	if m := ReadMango(dir, mangoNow); m.State != MangoError {
		t.Errorf("a symlinked panel reads %q note %q, want %q", m.State, m.Note, MangoError)
	}
}

// The panel's weekly series and regime events reach the page from the golden
// panel in the writer's oldest-first order, every field intact. Guards the
// `m.Weekly, m.Events = mangoWeeks(p.Weekly), mangoEvents(p.Events)` assignment.
func TestMangoReadsTheWeeklySeriesAndEvents(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(filepath.Join("testdata", "mango_panel.json"))
	if err != nil {
		t.Fatal(err)
	}
	m := ReadMango(mangoFixture(t, string(raw)), mangoNow)
	if m.State != MangoFresh {
		t.Fatalf("state %q note %q", m.State, m.Note)
	}
	want := []MangoWeek{
		{Week: "2026-10-05", Landings: 27, RejectedShare: 0.25},
		{Week: "2026-10-12", Landings: 34, RejectedShare: 0.125, Partial: true},
	}
	if !reflect.DeepEqual(m.Weekly, want) {
		t.Errorf("the weekly series reads %+v, want %+v", m.Weekly, want)
	}
	wantEvents := []MangoEvent{{Date: "2026-10-10", What: "flash seats replaced by Sonnet seats"}}
	if !reflect.DeepEqual(m.Events, wantEvents) {
		t.Errorf("the events read %+v, want %+v", m.Events, wantEvents)
	}
}

// The fixture's partial week reads as partial and the complete one does not:
// the flag reaches the page's payload as `partial` only on the week the writer
// marked, and a complete week leaves the key out. Guards the `Partial: w.Partial`
// copy in mangoWeeks, the Partial json tag on MangoWeek, and the input tag on
// mangoWeek. Removing the copy makes the partial week read as complete, so its
// row and payload entry go red.
func TestReadMangoWeeksCarryThePartialFlag(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(filepath.Join("testdata", "mango_panel.json"))
	if err != nil {
		t.Fatal(err)
	}
	m := ReadMango(mangoFixture(t, string(raw)), mangoNow)
	if m.State != MangoFresh {
		t.Fatalf("state %q note %q", m.State, m.Note)
	}
	want := []MangoWeek{
		{Week: "2026-10-05", Landings: 27, RejectedShare: 0.25},
		{Week: "2026-10-12", Landings: 34, RejectedShare: 0.125, Partial: true},
	}
	if !reflect.DeepEqual(m.Weekly, want) {
		t.Errorf("the weekly series reads %+v, want %+v", m.Weekly, want)
	}

	b, err := json.Marshal(m.Weekly)
	if err != nil {
		t.Fatal(err)
	}
	var weeks []map[string]any
	if err := json.Unmarshal(b, &weeks); err != nil {
		t.Fatal(err)
	}
	if len(weeks) != 2 {
		t.Fatalf("%d weeks in the payload, want 2", len(weeks))
	}
	if got, ok := weeks[0]["partial"]; ok {
		t.Errorf("a complete week carries partial=%v in the payload, want the key absent", got)
	}
	if got, ok := weeks[1]["partial"]; !ok || got != true {
		t.Errorf("the partial week carries partial=%v (present=%v), want true", got, ok)
	}
}

// The fixture's two runtime-era marks read oldest first, a panel without the
// key or no panel at all hands the page an empty list that marshals as
// `"era_marks":[]`, and a mark whose date is not a calendar day is dropped on
// its own. Guards the `m.EraMarks = mangoEvents(p.EraMarks)` assignment, the
// EraMarks initializer in ReadMango, and the reuse of mangoEvents' day check.
func TestReadMangoEraMarks(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(filepath.Join("testdata", "mango_panel.json"))
	if err != nil {
		t.Fatal(err)
	}
	m := ReadMango(mangoFixture(t, string(raw)), mangoNow)
	if m.State != MangoFresh {
		t.Fatalf("state %q note %q", m.State, m.Note)
	}
	want := []MangoEvent{
		{Date: "2026-10-29", What: "runtime era: sandbox"},
		{Date: "2026-11-10", What: "runtime era: pod"},
	}
	if !reflect.DeepEqual(m.EraMarks, want) {
		t.Errorf("era marks read %+v, want the fixture's two oldest first: %+v", m.EraMarks, want)
	}

	plain := mangoPanelJSON(t, mangoNow.Format(time.RFC3339),
		mangoTargetMap("manual_rescue", 37, "no-signal", "attempts in q3"))
	for _, tc := range []struct{ name, panel string }{
		{"a panel without the key", plain},
		{"no panel at all", ""},
	} {
		m := ReadMango(mangoFixture(t, tc.panel), mangoNow)
		if m.EraMarks == nil || len(m.EraMarks) != 0 {
			t.Errorf("%s: era marks read %+v, want an empty list", tc.name, m.EraMarks)
		}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `"era_marks":[]`) {
			t.Errorf("%s: the payload has no empty era_marks list: %s", tc.name, b)
		}
	}

	p := mangoPanelMap(mangoNow.Format(time.RFC3339),
		mangoTargetMap("manual_rescue", 37, "no-signal", "attempts in q3"))
	p["era_marks"] = []map[string]any{
		mangoEventRow("2026-13-01", "dropped"),
		mangoEventRow("2026-10-29", "kept"),
	}
	m = ReadMango(mangoFixture(t, mangoJSON(t, p)), mangoNow)
	if len(m.EraMarks) != 1 || m.EraMarks[0].What != "kept" {
		t.Errorf("era marks read %+v, want only the one with a calendar-day date", m.EraMarks)
	}
}

// The reader gives the era marks the same rules as the regime events: a what
// with invisible runes is stripped and cut at the free-text cap, and a list over
// the event cap keeps its newest marks. Guards that ReadMango passes p.EraMarks
// through mangoEvents rather than copying it straight.
func TestReadMangoEraMarksUseTheEventRules(t *testing.T) {
	t.Parallel()

	hostile := "bell:\x07 esc:\x1b[31m rlo:‮ invisible:​ <b>bold</b> " + strings.Repeat("é", 130)
	p := mangoPanelMap(mangoNow.Format(time.RFC3339),
		mangoTargetMap("manual_rescue", 37, "no-signal", "attempts in q3"))
	p["era_marks"] = []map[string]any{mangoEventRow("2026-10-29", hostile)}
	m := ReadMango(mangoFixture(t, mangoJSON(t, p)), mangoNow)
	if len(m.EraMarks) != 1 {
		t.Fatalf("%d era marks, want the one kept", len(m.EraMarks))
	}
	what := m.EraMarks[0].What
	for _, r := range what {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			t.Errorf("an era mark's what kept the invisible rune %U: %q", r, what)
		}
	}
	if !strings.HasPrefix(what, "bell: esc:[31m rlo: invisible: <b>bold</b> ") {
		t.Errorf("an era mark's what lost text it should have kept: %q", what)
	}
	if n := len([]rune(what)); n < mangoFreeTextMax || n > mangoFreeTextMax+1 {
		t.Errorf("an era mark's what is %d runes, want the %d-rune cap applied: %q", n, mangoFreeTextMax, what)
	}

	day := func(i int) string {
		return time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format(mangoDayLayout)
	}
	var marks []map[string]any
	for i := 0; i < mangoEventsMax+1; i++ {
		marks = append(marks, mangoEventRow(day(i), "mark"))
	}
	p = mangoPanelMap(mangoNow.Format(time.RFC3339),
		mangoTargetMap("manual_rescue", 37, "no-signal", "attempts in q3"))
	p["era_marks"] = marks
	m = ReadMango(mangoFixture(t, mangoJSON(t, p)), mangoNow)
	if len(m.EraMarks) != mangoEventsMax {
		t.Fatalf("%d era marks, want the %d-mark cap", len(m.EraMarks), mangoEventsMax)
	}
	if got := m.EraMarks[len(m.EraMarks)-1].Date; got != day(mangoEventsMax) {
		t.Errorf("the kept era marks end at %s, want the newest %s", got, day(mangoEventsMax))
	}
}

// mangoBandRow is one estimate band as the writer writes it.
func mangoBandRow(band string, landings int, rejected, overrun float64, thin bool) map[string]any {
	return map[string]any{
		"band": band, "landings": landings,
		"rejected_share": rejected, "overrun_share": overrun, "thin": thin,
	}
}

// The fixture's five estimate bands read through the page with every field
// intact, a panel without the key hands the page an empty list, and a row the
// reader cannot place is dropped on its own: a share outside 0..1, negative
// landings, or a sixth band past the cap. Guards the
// `m.EstimateBands = mangoEstimateBands(p.EstimateBands)` assignment in
// ReadMango, the EstimateBands initializer, the proportion and landings checks
// in mangoEstimateBands, its five-band break, and
// `cloudText(b.Band, mangoFreeTextMax)`.
func TestReadMangoEstimateBands(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(filepath.Join("testdata", "mango_panel.json"))
	if err != nil {
		t.Fatal(err)
	}
	m := ReadMango(mangoFixture(t, string(raw)), mangoNow)
	if m.State != MangoFresh {
		t.Fatalf("state %q note %q", m.State, m.Note)
	}
	want := []MangoBand{
		{Band: "6 min or under", Landings: 18, RejectedShare: 0.25, OverrunShare: 0, Thin: true},
		{Band: "6 to 8", Landings: 34, RejectedShare: 0.125, OverrunShare: 0.0625},
		{Band: "8 to 10", Landings: 52, RejectedShare: 0.5, OverrunShare: 0.125},
		{Band: "10 to 12", Landings: 41, RejectedShare: 0.75, OverrunShare: 0.25},
		{Band: "over 12", Landings: 27, RejectedShare: 0.375, OverrunShare: 0.125, Thin: true},
	}
	if !reflect.DeepEqual(m.EstimateBands, want) {
		t.Errorf("estimate bands read %+v, want the fixture's five: %+v", m.EstimateBands, want)
	}

	// A panel without the key reads as an empty list, and one the reader never
	// read still hands the page a list: estimate_bands marshals as [] rather
	// than null.
	plain := mangoPanelJSON(t, mangoNow.Format(time.RFC3339),
		mangoTargetMap("manual_rescue", 37, "no-signal", "attempts in q3"))
	for _, tc := range []struct{ name, panel string }{
		{"a panel without the key", plain},
		{"no panel at all", ""},
	} {
		m := ReadMango(mangoFixture(t, tc.panel), mangoNow)
		if m.EstimateBands == nil || len(m.EstimateBands) != 0 {
			t.Errorf("%s: estimate bands read %+v, want an empty list", tc.name, m.EstimateBands)
		}
		if b, err := json.Marshal(m); err != nil {
			t.Fatal(err)
		} else if !strings.Contains(string(b), `"estimate_bands":[]`) {
			t.Errorf("%s: the payload has no empty estimate_bands list: %s", tc.name, b)
		}
	}

	panelWithBands := func(bands ...map[string]any) string {
		p := mangoPanelMap(mangoNow.Format(time.RFC3339),
			mangoTargetMap("manual_rescue", 37, "no-signal", "attempts in q3"))
		p["estimate_bands"] = bands
		return mangoJSON(t, p)
	}
	oneBand := func(mutate func(row map[string]any)) string {
		row := mangoBandRow("6 to 8", 34, 0.125, 0.0625, false)
		mutate(row)
		return panelWithBands(row)
	}
	wantDropped := func(t *testing.T, m *Mango) {
		if len(m.EstimateBands) != 0 {
			t.Errorf("estimate bands read %+v, want none", m.EstimateBands)
		}
	}
	hostile := "bell:\x07 esc:\x1b[31m rlo:‮ invisible:​ <b>bold</b> " + strings.Repeat("é", 130)
	for _, tc := range []struct {
		name  string
		panel string
		want  func(t *testing.T, m *Mango)
	}{
		{"a rejected share above one", oneBand(func(row map[string]any) { row["rejected_share"] = 1.01 }), wantDropped},
		{"a rejected share below zero", oneBand(func(row map[string]any) { row["rejected_share"] = -0.01 }), wantDropped},
		{"an overrun share above one", oneBand(func(row map[string]any) { row["overrun_share"] = 1.01 }), wantDropped},
		{"negative landings", oneBand(func(row map[string]any) { row["landings"] = -1 }), wantDropped},
		{
			name: "shares at the bounds are proportions",
			panel: oneBand(func(row map[string]any) {
				row["landings"], row["rejected_share"], row["overrun_share"] = 0, 0, 1
			}),
			want: func(t *testing.T, m *Mango) {
				if got := m.EstimateBands; len(got) != 1 ||
					got[0].RejectedShare != 0 || got[0].OverrunShare != 1 {
					t.Errorf("a band at the bounds reads %+v, want it kept", got)
				}
			},
		},
		{
			name: "a sixth band is cut",
			panel: func() string {
				var bands []map[string]any
				for i := 0; i <= mangoEstimateBandsMax; i++ {
					bands = append(bands, mangoBandRow("band", i, 0.25, 0.125, false))
				}
				return panelWithBands(bands...)
			}(),
			want: func(t *testing.T, m *Mango) {
				if len(m.EstimateBands) != mangoEstimateBandsMax {
					t.Fatalf("%d bands, want the %d-band cap", len(m.EstimateBands), mangoEstimateBandsMax)
				}
				if last := m.EstimateBands[mangoEstimateBandsMax-1].Landings; last != mangoEstimateBandsMax-1 {
					t.Errorf("the kept bands end at the %dth, want the first %d", last, mangoEstimateBandsMax)
				}
			},
		},
		{
			name:  "a band name is stripped and capped",
			panel: oneBand(func(row map[string]any) { row["band"] = hostile }),
			want: func(t *testing.T, m *Mango) {
				if len(m.EstimateBands) != 1 {
					t.Fatalf("%d bands, want the one kept", len(m.EstimateBands))
				}
				name := m.EstimateBands[0].Band
				for _, r := range name {
					if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
						t.Errorf("a band name kept the invisible rune %U: %q", r, name)
					}
				}
				if !strings.HasPrefix(name, "bell: esc:[31m rlo: invisible: <b>bold</b> ") {
					t.Errorf("a band name lost text it should have kept: %q", name)
				}
				if n := len([]rune(name)); n < mangoFreeTextMax || n > mangoFreeTextMax+1 {
					t.Errorf("a band name is %d runes, want the %d-rune cap applied: %q", n, mangoFreeTextMax, name)
				}
			},
		},
	} {
		m := ReadMango(mangoFixture(t, tc.panel), mangoNow)
		if m.State != MangoFresh {
			t.Errorf("%s: state %q note %q, want %q", tc.name, m.State, m.Note, MangoFresh)
			continue
		}
		if m.Items != 412 || m.SnapshotHours != 168 {
			t.Errorf("%s: the drop took the panel's coverage: %+v", tc.name, m)
		}
		tc.want(t, m)
	}
}

// A panel from the writer before the trend keys existed reads as before, and
// one the reader never read still hands the page an empty list: weekly and
// events marshal as [] rather than null. Guards the Weekly and Events
// initializers in ReadMango and mangoWeeks' and mangoEvents' empty returns.
func TestMangoReadsAPanelWithoutTheTrend(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		dir  string
	}{
		{"panel without the keys", mangoFixture(t, mangoPanelJSON(t, mangoNow.Format(time.RFC3339),
			mangoTargetMap("manual_rescue", 37, "no-signal", "attempts in q3")))},
		{"no panel at all", mangoFixture(t, "")},
	} {
		m := ReadMango(tc.dir, mangoNow)
		if m.Weekly == nil || len(m.Weekly) != 0 {
			t.Errorf("%s: weekly reads %+v, want an empty list", tc.name, m.Weekly)
		}
		if m.Events == nil || len(m.Events) != 0 {
			t.Errorf("%s: events read %+v, want an empty list", tc.name, m.Events)
		}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(b, &payload); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"weekly", "events"} {
			if got := string(payload[key]); got != "[]" {
				t.Errorf("%s: %s marshals as %s, want []", tc.name, key, got)
			}
		}
	}
}

// Every row the reader cannot place is dropped on its own and the panel still
// reads fresh: a date that is not a calendar day, negative landings and a
// share outside 0..1 each cost their row, never the rest of the panel. Guards
// the week, landings and share checks in mangoWeeks and the date check in
// mangoEvents.
func TestMangoDropsTheRowsItCannotPlace(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		panel string
		want  func(t *testing.T, m *Mango)
	}{
		{
			name: "a week that is not a calendar day",
			panel: withTrend(t, []map[string]any{
				mangoWeekRow("2026-10-5", 27, 0.25),
				mangoWeekRow("2026-10-12", 34, 0.125),
			}, nil),
			want: func(t *testing.T, m *Mango) {
				if len(m.Weekly) != 1 || m.Weekly[0].Week != "2026-10-12" {
					t.Errorf("weekly reads %+v, want only the later week", m.Weekly)
				}
			},
		},
		{
			name: "a week with negative landings",
			panel: withTrend(t, []map[string]any{
				mangoWeekRow("2026-10-05", -1, 0.25),
				mangoWeekRow("2026-10-12", 34, 0.125),
			}, nil),
			want: func(t *testing.T, m *Mango) {
				if len(m.Weekly) != 1 || m.Weekly[0].Landings != 34 {
					t.Errorf("weekly reads %+v, want only the positive week", m.Weekly)
				}
			},
		},
		{
			name: "a week share below zero",
			panel: withTrend(t, []map[string]any{
				mangoWeekRow("2026-10-05", 27, -0.01),
			}, nil),
			want: func(t *testing.T, m *Mango) {
				if len(m.Weekly) != 0 {
					t.Errorf("weekly reads %+v, want none", m.Weekly)
				}
			},
		},
		{
			name: "a week share above one",
			panel: withTrend(t, []map[string]any{
				mangoWeekRow("2026-10-05", 27, 1.01),
			}, nil),
			want: func(t *testing.T, m *Mango) {
				if len(m.Weekly) != 0 {
					t.Errorf("weekly reads %+v, want none", m.Weekly)
				}
			},
		},
		{
			name: "a week share at the bounds",
			panel: withTrend(t, []map[string]any{
				mangoWeekRow("2026-10-05", 27, 0),
				mangoWeekRow("2026-10-12", 34, 1),
			}, nil),
			want: func(t *testing.T, m *Mango) {
				if len(m.Weekly) != 2 {
					t.Errorf("weekly at the bounds reads %+v", m.Weekly)
				}
			},
		},
		{
			name: "an event date that is not a calendar day",
			panel: withTrend(t, nil, []map[string]any{
				mangoEventRow("2026-13-01", "dropped"),
				mangoEventRow("2026-10-10", "kept"),
			}),
			want: func(t *testing.T, m *Mango) {
				if len(m.Events) != 1 || m.Events[0].What != "kept" {
					t.Errorf("events read %+v, want only the kept one", m.Events)
				}
			},
		},
	} {
		m := ReadMango(mangoFixture(t, tc.panel), mangoNow)
		if m.State != MangoFresh {
			t.Errorf("%s: state %q note %q, want %q", tc.name, m.State, m.Note, MangoFresh)
			continue
		}
		if m.Items != 412 || m.SnapshotHours != 168 {
			t.Errorf("%s: the drop took the panel's coverage: %+v", tc.name, m)
		}
		tc.want(t, m)
	}
}

// withTrend is a valid panel at mangoNow carrying the weekly and event rows
// given beside one target, each list left out when nil.
func withTrend(t *testing.T, weekly, events []map[string]any) string {
	t.Helper()
	p := mangoPanelMap(mangoNow.Format(time.RFC3339),
		mangoTargetMap("manual_rescue", 37, "no-signal", "attempts in q3"))
	if weekly != nil {
		p["weekly"] = weekly
	}
	if events != nil {
		p["events"] = events
	}
	return mangoJSON(t, p)
}

// A list over its cap keeps its newest entries: 27 weeks keep the last 26, 17
// events the last 16. Guards `out = out[len(out)-mangoWeeklyMax:]` in
// mangoWeeks and `out = out[len(out)-mangoEventsMax:]` in mangoEvents.
func TestMangoKeepsTheNewestRowsPastTheCap(t *testing.T) {
	t.Parallel()

	day := func(i int) string {
		return time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format(mangoDayLayout)
	}
	var weeks []map[string]any
	for i := 0; i < mangoWeeklyMax+1; i++ {
		weeks = append(weeks, mangoWeekRow(day(i), i, 0.25))
	}
	var events []map[string]any
	for i := 0; i < mangoEventsMax+1; i++ {
		events = append(events, mangoEventRow(day(i), "event"))
	}
	m := ReadMango(mangoFixture(t, withTrend(t, weeks, events)), mangoNow)
	if m.State != MangoFresh {
		t.Fatalf("state %q note %q", m.State, m.Note)
	}
	if len(m.Weekly) != mangoWeeklyMax {
		t.Fatalf("%d weeks, want the %d-row cap", len(m.Weekly), mangoWeeklyMax)
	}
	if first, last := m.Weekly[0], m.Weekly[len(m.Weekly)-1]; first.Landings != 1 || last.Landings != mangoWeeklyMax {
		t.Errorf("the kept weeks read %d..%d, want the newest (%d..%d)", first.Landings, last.Landings, 1, mangoWeeklyMax)
	}
	if len(m.Events) != mangoEventsMax {
		t.Fatalf("%d events, want the %d-event cap", len(m.Events), mangoEventsMax)
	}
	if got := m.Events[len(m.Events)-1].Date; got != day(mangoEventsMax) {
		t.Errorf("the kept events end at %s, want the newest %s", got, day(mangoEventsMax))
	}
}

// An event's what is another process's text: the invisible runes are stripped,
// an over-long one is cut at the 120-rune cap, and the markup that is left is
// drawn as text by the page. Guards `cloudText(e.What, mangoFreeTextMax)` in
// mangoEvents. The mark cloudText puts on a cut string is that helper's
// contract, which cloud_test.go pins.
func TestMangoStripsAndCapsTheTrendText(t *testing.T) {
	t.Parallel()

	hostile := "bell:\x07 esc:\x1b[31m rlo:‮ invisible:​ <b>bold</b> " + strings.Repeat("é", 130)
	p := mangoPanelMap(mangoNow.Format(time.RFC3339),
		mangoTargetMap("manual_rescue", 37, "no-signal", "attempts in q3"))
	p["events"] = []map[string]any{mangoEventRow("2026-10-10", hostile)}
	m := ReadMango(mangoFixture(t, mangoJSON(t, p)), mangoNow)
	if m.State != MangoFresh {
		t.Fatalf("state %q note %q", m.State, m.Note)
	}
	if len(m.Events) != 1 {
		t.Fatalf("%d events, want the one kept", len(m.Events))
	}
	for name, s := range map[string]string{
		"an event's what": m.Events[0].What,
	} {
		for _, r := range s {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				t.Errorf("%s kept the invisible rune %U: %q", name, r, s)
			}
		}
		if !strings.HasPrefix(s, "bell: esc:[31m rlo: invisible: <b>bold</b> ") {
			t.Errorf("%s lost text it should have kept: %q", name, s)
		}
		// The reader cuts the field at the free-text cap. The cleaned input is
		// longer than the cap, so a cap's worth of runes is kept; the mark
		// ClipText appends may cost one more, and its shape is that helper's
		// contract (cloud_test.go).
		if n := len([]rune(s)); n < mangoFreeTextMax || n > mangoFreeTextMax+1 {
			t.Errorf("%s is %d runes, want the %d-rune cap applied: %q", name, n, mangoFreeTextMax, s)
		}
	}
}

// mangoObject is a JSON object from a marshalled payload, failing the test when
// v is not one.
func mangoObject(t *testing.T, v any) map[string]any {
	t.Helper()
	obj, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%T is not a JSON object", v)
	}
	return obj
}

// mangoFirstObject is the first element of a JSON array of objects, failing the
// test when v is not one.
func mangoFirstObject(t *testing.T, v any) map[string]any {
	t.Helper()
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		t.Fatalf("%T is not a non-empty JSON array", v)
	}
	return mangoObject(t, arr[0])
}

// The page payload names the keys as the writer's file does, so the reader and
// the page speak one schema. Guards the json tags on Mango.Weekly, MangoWeek,
// MangoEvent, Mango.EraMarks and MangoBand.
func TestMangoPayloadCarriesTheWritersKeyNames(t *testing.T) {
	t.Parallel()

	p := mangoPanelMap(mangoNow.Format(time.RFC3339))
	partialWeek := mangoWeekRow("2026-10-05", 27, 0.25)
	partialWeek["partial"] = true
	p["weekly"] = []map[string]any{partialWeek}
	p["events"] = []map[string]any{mangoEventRow("2026-10-10", "flash seats")}
	p["era_marks"] = []map[string]any{mangoEventRow("2026-10-29", "runtime era: sandbox")}
	p["estimate_bands"] = []map[string]any{mangoBandRow("6 to 8", 34, 0.125, 0.0625, true)}
	m := ReadMango(mangoFixture(t, mangoJSON(t, p)), mangoNow)
	if m.State != MangoFresh {
		t.Fatalf("state %q note %q", m.State, m.Note)
	}

	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(b, &payload); err != nil {
		t.Fatal(err)
	}
	keys := func(at string, obj map[string]any, want ...string) {
		t.Helper()
		for _, k := range want {
			if _, ok := obj[k]; !ok {
				t.Errorf("%s carries no %q: %v", at, k, obj)
			}
		}
	}
	keys("the panel", payload, "weekly", "events", "era_marks", "estimate_bands")
	keys("a week", mangoFirstObject(t, payload["weekly"]), "week", "landings", "rejected_share", "partial")
	keys("an event", mangoFirstObject(t, payload["events"]), "date", "what")
	keys("an era mark", mangoFirstObject(t, payload["era_marks"]), "date", "what")
	keys("a band", mangoFirstObject(t, payload["estimate_bands"]),
		"band", "landings", "rejected_share", "overrun_share", "thin")
}
