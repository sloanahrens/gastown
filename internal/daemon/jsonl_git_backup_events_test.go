package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beadsql"
)

// eventsTestRow is one row of a fake events table, in the form Dolt exports it
// for the two columns the append orders by.
type eventsTestRow struct {
	id        string
	createdAt string
}

// eventsTableFake stands in for a database's events table: rows is what the
// table holds, and each export writes in created_at, id order the rows its
// query admits, as Dolt would: its created_at bound or page keyset, up to its
// page limit. Every row goes through the bound, so a row stamped before it is
// not returned however it arrived in the table.
type eventsTableFake struct {
	rows     []eventsTestRow
	queries  []string
	padBytes int                     // a payload of that many bytes on every row
	values   map[string]eventsValues // the value columns of the rows, by id
	count    *int                    // the event_count answer; nil answers with the rows the fake holds
}

// eventsValues are a fake row's three text columns, which the page-size query sums.
type eventsValues struct{ oldValue, newValue, comment string }

// eventsSizesTable is the table name the page-size read exports under.
const eventsSizesTable = "event_sizes"

func writeEventColumns(dir string) (int, error) {
	return eventsColumnsExport("old_value", "id", "issue_id", "event_type", "actor", "created_at", "comment", "new_value")("event_columns", beadsql.Query{}, dir, "", 0)
}

// withEventColumns wraps a fake table exporter: the column guard's event_columns
// read gets the eight known columns, and every other table goes to export.
func withEventColumns(export jsonlTableExporter) jsonlTableExporter {
	return func(table string, q beadsql.Query, dir, dataDir string, budget time.Duration) (int, error) {
		if table == "event_columns" {
			return writeEventColumns(dir)
		}
		return export(table, q, dir, dataDir, budget)
	}
}

// writeEventsLast writes the last-row query's answer for lines: the newest (created_at, id) row, or none.
func writeEventsLast(dir string, lines []string) (int, error) {
	var newest eventsRow
	for i, line := range lines {
		row, err := parseEventRow(line)
		if err != nil {
			return 0, err
		}
		if i == 0 || eventsRowLess(newest, row) {
			newest = row
		}
	}
	if len(lines) == 0 {
		return 0, os.WriteFile(filepath.Join(dir, "event_last.jsonl"), nil, 0644)
	}
	return 1, os.WriteFile(filepath.Join(dir, "event_last.jsonl"), []byte(eventsLine(newest.id, newest.createdAt)+"\n"), 0644)
}

// eventsSizeRow is one row of the page-size read: id, created_at and value_bytes.
type eventsSizeRow struct {
	ID         string `json:"id"`
	CreatedAt  string `json:"created_at"`
	ValueBytes int64  `json:"value_bytes"`
}

// eventsSizeLines answers the page-size query for the page lines a fake would
// serve: one size row per line, in the same order.
func eventsSizeLines(lines []string) ([]string, error) {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		var row struct {
			eventsSizeRow
			OldValue string `json:"old_value"`
			NewValue string `json:"new_value"`
			Comment  string `json:"comment"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, err
		}
		row.ValueBytes = int64(len(row.OldValue) + len(row.NewValue) + len(row.Comment))
		b, err := json.Marshal(row.eventsSizeRow)
		if err != nil {
			return nil, err
		}
		out = append(out, string(b))
	}
	return out, nil
}

// exporter is the fake's jsonlTableExportFn: events queries, the last row, and other tables.
func (f *eventsTableFake) exporter(t *testing.T, others map[string]int) jsonlTableExporter {
	t.Helper()
	return func(table string, q beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
		if table == "event_columns" {
			return writeEventColumns(dir)
		}
		if table == "event_count" {
			n := len(f.rows)
			if f.count != nil {
				n = *f.count
			}
			return 1, os.WriteFile(filepath.Join(dir, table+".jsonl"), []byte(fmt.Sprintf("{\"n\":%d}\n", n)), 0644)
		}
		if table != "events" && table != eventsSizesTable && table != "event_last" {
			writeNLines(t, filepath.Join(dir, table+".jsonl"), others[table])
			return others[table], nil
		}
		text, err := q.Inline()
		if err != nil {
			t.Fatalf("events query: %v", err)
		}
		f.queries = append(f.queries, text)
		if table == "event_last" {
			var lines []string
			for _, row := range f.rows {
				lines = append(lines, eventsLine(row.id, row.createdAt))
			}
			n, err := writeEventsLast(dir, lines)
			if err != nil {
				t.Fatalf("writing the fake last-row read: %v", err)
			}
			return n, nil
		}
		bound, bounded := eventsQueryBound(text)
		var read []eventsTestRow
		for _, row := range f.rows {
			if bounded && row.createdAt < bound {
				continue
			}
			if !eventsRowPastKeyset(text, row) {
				continue
			}
			read = append(read, row)
		}
		sort.SliceStable(read, func(i, j int) bool {
			if read[i].createdAt != read[j].createdAt {
				return read[i].createdAt < read[j].createdAt
			}
			return read[i].id < read[j].id
		})
		if limit, ok := eventsQueryLimit(text); ok && len(read) > limit {
			read = read[:limit]
		}
		var lines []string
		for _, row := range read {
			fields := map[string]string{"id": row.id, "created_at": row.createdAt}
			if f.padBytes > 0 {
				fields["payload"] = strings.Repeat("x", f.padBytes)
			}
			if v, ok := f.values[row.id]; ok {
				fields["old_value"], fields["new_value"], fields["comment"] = v.oldValue, v.newValue, v.comment
			}
			line, err := json.Marshal(fields)
			if err != nil {
				t.Fatalf("marshalling row %s: %v", row.id, err)
			}
			lines = append(lines, string(line))
		}
		if table == eventsSizesTable {
			sizes, err := eventsSizeLines(lines)
			if err != nil {
				t.Fatalf("sizing the fake events rows: %v", err)
			}
			lines = sizes
		}
		body := ""
		if len(lines) > 0 {
			body = strings.Join(lines, "\n") + "\n"
		}
		if err := os.WriteFile(filepath.Join(dir, table+".jsonl"), []byte(body), 0644); err != nil {
			t.Fatalf("writing the fake events read: %v", err)
		}
		return len(lines), nil
	}
}

var eventsQueryBoundPattern = regexp.MustCompile(`created_at >= '([^']+)'`)

// eventsQueryBound is the created_at bound an events query carries, if any.
func eventsQueryBound(text string) (string, bool) {
	m := eventsQueryBoundPattern.FindStringSubmatch(text)
	if m == nil {
		return "", false
	}
	return m[1], true
}

var (
	eventsQueryKeysetPattern = regexp.MustCompile(`created_at > '([^']+)' OR \(created_at = '[^']+' AND id > '([^']+)'\)`)
	eventsQueryAfterPattern  = regexp.MustCompile(`created_at > '([^']+)' ORDER BY created_at`)
	eventsQueryGroupPattern  = regexp.MustCompile(`created_at = '([^']+)'(?: AND id > '([^']+)')? ORDER BY id`)
	eventsQueryLimitPattern  = regexp.MustCompile(`LIMIT (\d+)$`)
)

// eventsRowPastKeyset reports whether row comes after the keyset a page query
// names, or is admitted by an After or Group keyset statement. A query that
// names none admits every row.
func eventsRowPastKeyset(text string, row eventsTestRow) bool {
	if m := eventsQueryKeysetPattern.FindStringSubmatch(text); m != nil {
		return row.createdAt > m[1] || (row.createdAt == m[1] && row.id > m[2])
	}
	if m := eventsQueryGroupPattern.FindStringSubmatch(text); m != nil {
		return row.createdAt == m[1] && (m[2] == "" || row.id > m[2])
	}
	m := eventsQueryAfterPattern.FindStringSubmatch(text)
	return m == nil || row.createdAt > m[1]
}

// eventsQueryLimit is the row count a page query asks for, if it names one.
func eventsQueryLimit(text string) (int, bool) {
	m := eventsQueryLimitPattern.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// rowQueries is queries without the page-size reads that plan the chunks of an
// events page or the full export's last-row read, which is not a page.
func rowQueries(queries []string) []string {
	return slices.DeleteFunc(slices.Clone(queries), func(q string) bool {
		return strings.Contains(q, " AS value_bytes FROM") || strings.Contains(q, "ORDER BY created_at DESC")
	})
}

// TestEventsFakeAnswersSizeQuery: a fake given the page-size query writes one size row per page row, in page
// order, with the summed bytes of its value columns, and honors the page's keyset and limit (gt-2q484d).
func TestEventsFakeAnswersSizeQuery(t *testing.T) {
	t.Parallel()
	const id1, id2, id3 = "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002", "00000000-0000-0000-0000-000000000003"
	fake := &eventsTableFake{
		rows:   []eventsTestRow{{id1, "2026-10-31 10:00:00"}, {id2, "2026-10-31 10:00:01"}, {id3, "2026-10-31 10:00:01"}},
		values: map[string]eventsValues{id1: {"abc", "de", "f"}, id3: {newValue: "xyz"}},
	}
	export := fake.exporter(t, nil)
	for _, tc := range []struct {
		name string
		q    beadsql.Query
		want []eventsSizeRow
	}{
		{"the first page", beadsql.BackupEventsAfterSizes("hq", "", 2), []eventsSizeRow{{id1, "2026-10-31 10:00:00", 6}, {id2, "2026-10-31 10:00:01", 0}}},
		{"the rows after the first", beadsql.BackupEventsAfterSizes("hq", "2026-10-31 10:00:00", 5), []eventsSizeRow{{id2, "2026-10-31 10:00:01", 0}, {id3, "2026-10-31 10:00:01", 3}}},
		{"no rows after the last", beadsql.BackupEventsAfterSizes("hq", "2026-10-31 10:00:01", 5), nil},
		{"the rest of one second's group", beadsql.BackupEventsGroupSizes("hq", "2026-10-31 10:00:01", id2, 5), []eventsSizeRow{{id3, "2026-10-31 10:00:01", 3}}},
	} {
		dir := t.TempDir()
		if _, err := export(eventsSizesTable, tc.q, dir, "/data", time.Minute); err != nil {
			t.Fatalf("%s: size read: %v", tc.name, err)
		}
		paths, err := jsonlShardPaths(dir, eventsSizesTable)
		if err != nil {
			t.Fatalf("%s: listing the size read: %v", tc.name, err)
		}
		var got []eventsSizeRow
		for _, path := range paths {
			lines, err := readEventLines(path)
			if err != nil {
				t.Fatalf("%s: reading %s: %v", tc.name, filepath.Base(path), err)
			}
			for _, line := range lines {
				var row eventsSizeRow
				if err := json.Unmarshal([]byte(line), &row); err != nil {
					t.Fatalf("%s: size row %q: %v", tc.name, line, err)
				}
				got = append(got, row)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: size rows = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestFakeExportersAnswerLastRowQuery(t *testing.T) {
	t.Parallel()
	const id, newest = "00000000-0000-0000-0000-00000000000", "00000000-0000-0000-0000-000000000002"
	for i, tc := range []struct {
		export jsonlTableExporter
		want   string
	}{
		{(&eventsTableFake{rows: []eventsTestRow{{id + "1", "2026-10-31 10:00:00"}, {id + "3", "2026-10-31 10:00:02"}, {id + "2", "2026-10-31 10:00:01"}}}).exporter(t, nil), eventsLine(id+"3", "2026-10-31 10:00:02") + "\n"},
		{(&eventsTableFake{}).exporter(t, nil), ""},
		{(&eventsPageExport{rows: []string{eventsLine(id+"1", "2026-10-31 10:00:00"), eventsLine(id+"3", "2026-10-31 10:00:02"), eventsLine(id+"2", "2026-10-31 10:00:01")}}).export, eventsLine(id+"3", "2026-10-31 10:00:02") + "\n"},
		{tableRowsFake(t, map[string]int{"events": 3}, nil), eventsLine(newest, "2026-10-21 12:00:00") + "\n"},
		{samplesExportFake(t, clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)), map[string]int{"events": 3}, 0, nil), eventsLine(newest, "2026-10-21 12:00:00") + "\n"},
		{ratioExportFake(t, clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)), map[string]int{"events": 3}, nil, nil), eventsLine(newest, "2026-10-21 12:00:00") + "\n"},
	} {
		dir := t.TempDir()
		n, err := tc.export("event_last", beadsql.BackupEventsLast("hq"), dir, "/data", time.Minute)
		body, readErr := os.ReadFile(filepath.Join(dir, "event_last.jsonl"))
		if err != nil || readErr != nil || string(body) != tc.want || n != strings.Count(tc.want, "\n") {
			t.Errorf("case %d: wrote %d rows %q (%v, %v), want %q", i, n, body, err, readErr, tc.want)
		}
	}
}

// TestEventsSizeLinesRefusesAMalformedRow: a page line that is not JSON is refused, not sized as an empty row (gt-2q484d).
func TestEventsSizeLinesRefusesAMalformedRow(t *testing.T) {
	t.Parallel()
	if got, err := eventsSizeLines([]string{`{"id":`}); err == nil {
		t.Errorf("sizes = %q, want an error for a malformed row", got)
	}
}

// eventsExportIDs is the ids the events export in dir holds, in file order.
func eventsExportIDs(t *testing.T, dir string) []string {
	t.Helper()
	paths, err := jsonlShardPaths(dir, "events")
	if err != nil {
		t.Fatalf("listing the events export: %v", err)
	}
	var ids []string
	for _, path := range paths {
		lines, err := readEventLines(path)
		if err != nil {
			t.Fatalf("reading %s: %v", filepath.Base(path), err)
		}
		for _, line := range lines {
			var row struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatalf("%s holds a line that is not a row: %v", filepath.Base(path), err)
			}
			ids = append(ids, row.ID)
		}
	}
	return ids
}

// TestExportEventsAppendsOnlyTheRowsSinceItsBoundary: the second cycle reads
// from the boundary the first recorded, adds the row stamped in that same
// second inside the run it belongs to, and leaves every row in the file once,
// in created_at, id order (gt-l7eeb).
func TestExportEventsAppendsOnlyTheRowsSinceItsBoundary(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
	fake := &eventsTableFake{rows: []eventsTestRow{
		{"e1", "2026-10-31 10:00:00"},
		{"e2", "2026-10-31 10:00:00"},
		{"e3a", "2026-10-31 10:01:00"},
		{"e3b", "2026-10-31 10:01:00"},
	}}
	d.jsonlTableExportFn = fake.exporter(t, nil)
	gitRepo := t.TempDir()
	dbDir := filepath.Join(gitRepo, "hq")
	dataDir := t.TempDir()

	if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
		t.Fatalf("first export: %v", err)
	}
	if bound, ok := eventsQueryBound(rowQueries(fake.queries)[0]); ok {
		t.Fatalf("the first export read from the bound %q; it has no boundary yet", bound)
	}
	if got, want := eventsExportIDs(t, dbDir), []string{"e1", "e2", "e3a", "e3b"}; !slices.Equal(got, want) {
		t.Fatalf("first export holds %v, want %v", got, want)
	}

	// A new row lands in the boundary second, and one later.
	fake.rows = append(fake.rows,
		eventsTestRow{"e3c", "2026-10-31 10:01:00"},
		eventsTestRow{"e4", "2026-10-31 10:02:00"},
	)
	n, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false)
	if err != nil {
		t.Fatalf("second export: %v", err)
	}
	if len(rowQueries(fake.queries)) != 3 { // the full pass walks two statements and the append is one
		t.Fatalf("the events table was read %d times, want 3", len(rowQueries(fake.queries)))
	}
	if bound, ok := eventsQueryBound(rowQueries(fake.queries)[2]); !ok || bound != "2026-10-31 10:01:00" {
		t.Errorf("the second export read from bound %q (bounded %v), want 2026-10-31 10:01:00:\n%s", bound, ok, rowQueries(fake.queries)[2])
	}
	wantIncremental, err := beadsql.BackupEventsCut("hq", "2026-10-31 10:01:00").Inline()
	if err != nil {
		t.Fatal(err)
	}
	if got := rowQueries(fake.queries)[2]; got != wantIncremental {
		t.Errorf("the incremental read asked %q, want the cut statement %q", got, wantIncremental)
	}
	if got, want := eventsExportIDs(t, dbDir), []string{"e1", "e2", "e3a", "e3b", "e3c", "e4"}; !slices.Equal(got, want) {
		t.Errorf("the export holds %v, want every row once in created_at, id order: %v", got, want)
	}
	if n != 6 {
		t.Errorf("exportDatabaseToJsonl = %d, want the 6 rows the file holds", n)
	}
	state, err := readEventsExportState(dbDir)
	if err != nil {
		t.Fatalf("reading the state: %v", err)
	}
	if state.Rows != 6 || state.LastCreatedAt != "2026-10-31 10:02:00" {
		t.Errorf("state = %+v, want 6 rows ending at 2026-10-31 10:02:00", state)
	}
}

// TestExportEventsFallsBackToTheWholeTable: a state it cannot read, and a file
// whose row count disagrees with it, each send the next export to the whole
// table — a boundary it does not hold is never appended from (gt-l7eeb).
func TestExportEventsFallsBackToTheWholeTable(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		damage func(t *testing.T, dbDir string)
	}{
		{"missing state", func(t *testing.T, dbDir string) {
			if err := os.Remove(eventsExportStatePath(dbDir)); err != nil {
				t.Fatal(err)
			}
		}},
		{"unreadable state", func(t *testing.T, dbDir string) {
			if err := os.WriteFile(eventsExportStatePath(dbDir), []byte("not json\n"), 0644); err != nil {
				t.Fatal(err)
			}
		}},
		{"row count disagrees with the state", func(t *testing.T, dbDir string) {
			f, err := os.OpenFile(filepath.Join(dbDir, "events.jsonl"), os.O_APPEND|os.O_WRONLY, 0644)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString(`{"id":"stray","created_at":"2026-10-31 10:00:00"}` + "\n"); err != nil {
				t.Fatal(err)
			}
		}},
		{"export is missing", func(t *testing.T, dbDir string) {
			if err := os.Remove(filepath.Join(dbDir, "events.jsonl")); err != nil {
				t.Fatal(err)
			}
		}},
		{"state records no boundary", func(t *testing.T, dbDir string) {
			state := `{"version":1,"last_created_at":"","rows":2,"full_exported_at":"2026-10-31T10:05:00Z"}`
			if err := os.WriteFile(eventsExportStatePath(dbDir), []byte(state+"\n"), 0644); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _ := backupTestDaemon(t)
			d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
			fake := &eventsTableFake{rows: []eventsTestRow{
				{"e1", "2026-10-31 10:00:00"},
				{"e2", "2026-10-31 10:01:00"},
			}}
			d.jsonlTableExportFn = fake.exporter(t, nil)
			gitRepo := t.TempDir()
			dbDir := filepath.Join(gitRepo, "hq")
			dataDir := t.TempDir()

			if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
				t.Fatalf("first export: %v", err)
			}
			tt.damage(t, dbDir)
			if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
				t.Fatalf("second export: %v", err)
			}

			if len(rowQueries(fake.queries)) != 4 { // two full passes walk two statements each
				t.Fatalf("the events table was read %d times, want 4", len(rowQueries(fake.queries)))
			}
			if bound, ok := eventsQueryBound(rowQueries(fake.queries)[2]); ok {
				t.Errorf("the second export read from the bound %q; it cannot trust a state it could not check", bound)
			}
			if got, want := eventsExportIDs(t, dbDir), []string{"e1", "e2"}; !slices.Equal(got, want) {
				t.Errorf("the export holds %v, want the whole table %v", got, want)
			}
		})
	}
}

// TestExportEventsRereadsTheWholeTableEveryDay: an event of a deleted issue is
// removed from the table by the foreign-key cascade, and only a whole-table
// read takes it out of the append-only file. The read runs once the boundary
// is a day old (gt-l7eeb).
func TestExportEventsRereadsTheWholeTableEveryDay(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
	d.clock = clk
	fake := &eventsTableFake{rows: []eventsTestRow{
		{"e1", "2026-10-31 10:00:00"},
		{"e2", "2026-10-31 10:01:00"},
	}}
	d.jsonlTableExportFn = fake.exporter(t, nil)
	gitRepo := t.TempDir()
	dbDir := filepath.Join(gitRepo, "hq")
	dataDir := t.TempDir()

	if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
		t.Fatalf("first export: %v", err)
	}

	// e1's issue is deleted, and the day turns over.
	fake.rows = fake.rows[1:]
	clk.Advance(eventsFullExportEvery)

	if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
		t.Fatalf("second export: %v", err)
	}
	if len(rowQueries(fake.queries)) != 4 { // two full passes walk two statements each
		t.Fatalf("the events table was read %d times, want 4", len(rowQueries(fake.queries)))
	}
	if bound, ok := eventsQueryBound(rowQueries(fake.queries)[2]); ok {
		t.Errorf("the daily export read from the bound %q, want the whole table", bound)
	}
	if got, want := eventsExportIDs(t, dbDir), []string{"e2"}; !slices.Equal(got, want) {
		t.Errorf("the export holds %v, want %v once the deleted issue's event is gone", got, want)
	}
}

// TestExportEventsAppendNeverDuplicatesTheBoundary: an export that is a day
// short of the daily read appends the rows of the boundary second once, even
// though the query hands them back every cycle.
func TestExportEventsAppendNeverDuplicatesTheBoundary(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
	fake := &eventsTableFake{rows: []eventsTestRow{{"e1", "2026-10-31 10:00:00"}}}
	d.jsonlTableExportFn = fake.exporter(t, nil)
	gitRepo := t.TempDir()
	dbDir := filepath.Join(gitRepo, "hq")
	dataDir := t.TempDir()

	for i := 0; i < 3; i++ {
		if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
			t.Fatalf("export %d: %v", i+1, err)
		}
	}
	if got, want := eventsExportIDs(t, dbDir), []string{"e1"}; !slices.Equal(got, want) {
		t.Errorf("the export holds %v after three cycles, want %v", got, want)
	}
	for i, q := range rowQueries(fake.queries)[2:] { // the first full pass walks two statements
		if bound, ok := eventsQueryBound(q); !ok || bound != "2026-10-31 10:00:00" {
			t.Errorf("cycle %d read from bound %q (bounded %v), want the boundary the file ends at", i+2, bound, ok)
		}
	}
}

// TestExportEventsKeepsTheBoundaryRowsWhenAnAppendStaysInTheSecond: a cycle
// whose only new rows are stamped at the boundary second grows the run the file
// ends in, and the ids that run already held stay known to the next cycle. A
// boundary list replaced by the fresh rows alone reads them as new and appends
// them a second time (gt-l7eeb).
func TestExportEventsKeepsTheBoundaryRowsWhenAnAppendStaysInTheSecond(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
	fake := &eventsTableFake{rows: []eventsTestRow{{"e1", "2026-10-31 10:00:00"}}}
	d.jsonlTableExportFn = fake.exporter(t, nil)
	gitRepo := t.TempDir()
	dbDir := filepath.Join(gitRepo, "hq")
	dataDir := t.TempDir()
	export := func(cycle int) {
		t.Helper()
		if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
			t.Fatalf("cycle %d: %v", cycle, err)
		}
	}

	export(1) // the whole table, ending at 10:00:00 with e1
	fake.rows = append(fake.rows, eventsTestRow{"e2", "2026-10-31 10:01:00"})
	export(2) // the boundary moves to 10:01:00, whose run holds e2
	// Every row from here on is stamped at the boundary second the file ends
	// on, so each cycle adds to the run the previous one recorded.
	fake.rows = append(fake.rows, eventsTestRow{"e3", "2026-10-31 10:01:00"})
	export(3)
	export(4) // no new row: the boundary run read back must be recognised

	want := []string{"e1", "e2", "e3"}
	if got := eventsExportIDs(t, dbDir); !slices.Equal(got, want) {
		t.Errorf("the export holds %v, want every row once in created_at, id order: %v", got, want)
	}
	state, err := readEventsExportState(dbDir)
	if err != nil {
		t.Fatalf("reading the state: %v", err)
	}
	if state.Rows != len(want) {
		t.Errorf("state.Rows = %d, want the %d rows the file holds", state.Rows, len(want))
	}
	if state.LastCreatedAt != "2026-10-31 10:01:00" {
		t.Errorf("state.LastCreatedAt = %q, want the second the file ends at", state.LastCreatedAt)
	}
	for i, q := range rowQueries(fake.queries)[3:] { // the first full pass walks two statements before cycle 2
		if bound, ok := eventsQueryBound(q); !ok || bound != "2026-10-31 10:01:00" {
			t.Errorf("cycle %d read from bound %q (bounded %v), want the boundary the file ends at", i+3, bound, ok)
		}
	}
}

// TestAppendEventRowsKeepsAShardedExportInOrder: the append merges the new
// boundary rows into the run the file ends in and, when the last shard fills,
// continues in a shard of its own without losing a row.
func TestAppendEventRowsKeepsAShardedExportInOrder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rows := []json.RawMessage{
		json.RawMessage(`{"id":"e1","created_at":"2026-10-31 10:00:00","payload":"` + strings.Repeat("x", 120) + `"}`),
		json.RawMessage(`{"id":"e2","created_at":"2026-10-31 10:01:00","payload":"` + strings.Repeat("x", 120) + `"}`),
	}
	if _, err := writeTableShards(dir, "events", rows, 400); err != nil {
		t.Fatalf("writing the export: %v", err)
	}
	state := &eventsExportState{Version: eventsExportStateVersion, LastCreatedAt: "2026-10-31 10:01:00", BoundaryIDs: []string{"e2"}, Rows: 2}

	appended, err := appendEventRows(dir, []json.RawMessage{
		json.RawMessage(`{"id":"e2","created_at":"2026-10-31 10:01:00","payload":"` + strings.Repeat("x", 120) + `"}`),
		json.RawMessage(`{"id":"e3","created_at":"2026-10-31 10:02:00","payload":"` + strings.Repeat("x", 120) + `"}`),
	}, state, 400, jsonlShardHardLimit)
	if err != nil {
		t.Fatalf("appendEventRows: %v", err)
	}
	if appended != 1 {
		t.Errorf("appended = %d, want 1 (the boundary row is already in the file)", appended)
	}
	if got, want := eventsExportIDs(t, dir), []string{"e1", "e2", "e3"}; !slices.Equal(got, want) {
		t.Errorf("the export holds %v, want %v", got, want)
	}
	if paths, err := jsonlShardPaths(dir, "events"); err != nil || len(paths) < 2 {
		t.Errorf("the export holds %d shards (%v), want the append to have cut a new one", len(paths), err)
	}
	if state.Rows != 3 || state.LastCreatedAt != "2026-10-31 10:02:00" || !slices.Equal(state.BoundaryIDs, []string{"e3"}) {
		t.Errorf("state = %+v, want 3 rows ending at e3", state)
	}
}

// TestAppendEventRowsRefusesABoundaryRunAcrossShards: when the rows of the
// boundary second fill the last shard and continue into the one before it, the
// append cannot merge them in one file, so it reports that instead of writing a
// file that is out of order.
func TestAppendEventRowsRefusesABoundaryRunAcrossShards(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	row := func(id string) json.RawMessage {
		return json.RawMessage(`{"id":"` + id + `","created_at":"2026-10-31 10:00:00","payload":"` + strings.Repeat("x", 120) + `"}`)
	}
	if _, err := writeTableShards(dir, "events", []json.RawMessage{row("e1"), row("e2")}, 150); err != nil {
		t.Fatalf("writing the export: %v", err)
	}
	state := &eventsExportState{Version: eventsExportStateVersion, LastCreatedAt: "2026-10-31 10:00:00", BoundaryIDs: []string{"e1", "e2"}, Rows: 2}

	_, err := appendEventRows(dir, []json.RawMessage{row("e3")}, state, 150, jsonlShardHardLimit)
	if err == nil {
		t.Fatal("the append accepted a boundary run that spans shards")
	}
	if !strings.Contains(err.Error(), "span") {
		t.Errorf("error = %v, want it to name the span", err)
	}
}

// TestAppendNewEventsRefusesARowOlderThanTheBoundary covers the defensive
// guard alone: Dolt's bound does not return a row stamped before it, but a
// staged read that did would be unplaceable at the end of the file, so the
// append refuses it and leaves the export as it was (gt-l7eeb).
func TestAppendNewEventsRefusesARowOlderThanTheBoundary(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	d.clock = clockwork.NewFakeClockAt(eventsFailureNow)
	dir := t.TempDir()
	seedEventsExport(t, dir, eventsTestRow{"e1", "2026-10-31 10:00:00"})
	before := snapshotEventsExport(t, dir)
	state, err := readEventsExportState(dir)
	if err != nil {
		t.Fatalf("reading the seeded state: %v", err)
	}

	_, err = d.appendNewEvents("hq", dir, t.TempDir(), time.Minute,
		stagedEventsExport(eventsLine("e0", "2026-10-31 09:00:00")), state)
	if err == nil {
		t.Fatal("the append accepted a row stamped before the boundary")
	}
	if !strings.Contains(err.Error(), "older than the boundary") {
		t.Errorf("error = %v, want it to say the row is older than the boundary", err)
	}
	before.assertHeld(t, dir)
}

// TestExportEventsRebuildsTheWholeTableWhenTheAppendFails: an incremental read
// that fails cannot be built on, so the cycle reads the whole table with what
// is left of its budget and replaces the export (gt-l7eeb).
func TestExportEventsRebuildsTheWholeTableWhenTheAppendFails(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
	fake := &eventsTableFake{rows: []eventsTestRow{
		{"e1", "2026-10-31 10:00:00"},
		{"e2", "2026-10-31 10:01:00"},
	}}
	base := fake.exporter(t, nil)
	killIncremental := true
	d.jsonlTableExportFn = func(table string, q beadsql.Query, dir, dataDir string, budget time.Duration) (int, error) {
		if table == "events" && killIncremental {
			text, err := q.Inline()
			if err != nil {
				t.Fatalf("events query: %v", err)
			}
			if _, bounded := eventsQueryBound(text); bounded {
				killIncremental = false
				return 0, errors.New("the incremental read was killed")
			}
		}
		return base(table, q, dir, dataDir, budget)
	}
	gitRepo := t.TempDir()
	dbDir := filepath.Join(gitRepo, "hq")
	dataDir := t.TempDir()

	if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
		t.Fatalf("first export: %v", err)
	}
	if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
		t.Fatalf("second export: %v", err)
	}
	if len(rowQueries(fake.queries)) != 4 { // the first and fallback full passes walk two statements each
		t.Fatalf("the events table was read %d times, want 4", len(rowQueries(fake.queries)))
	}
	if bound, ok := eventsQueryBound(rowQueries(fake.queries)[2]); ok {
		t.Errorf("the fallback still read from bound %q, want the whole table", bound)
	}
	if got, want := eventsExportIDs(t, dbDir), []string{"e1", "e2"}; !slices.Equal(got, want) {
		t.Errorf("the export holds %v, want the whole table %v", got, want)
	}
}

// TestFullExportCatchesALateCommittedRow: a row that commits after the export
// passed its second, carrying an older created_at, is not returned by the
// incremental read; the daily whole-table pass is what includes it, exactly
// once (gt-l7eeb).
func TestFullExportCatchesALateCommittedRow(t *testing.T) {
	t.Parallel()
	d, _ := backupTestDaemon(t)
	clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
	d.clock = clk
	fake := &eventsTableFake{rows: []eventsTestRow{
		{"e1", "2026-10-31 10:00:00"},
		{"e2", "2026-10-31 10:01:00"},
	}}
	d.jsonlTableExportFn = fake.exporter(t, nil)
	gitRepo := t.TempDir()
	dbDir := filepath.Join(gitRepo, "hq")
	dataDir := t.TempDir()

	if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
		t.Fatalf("first export: %v", err)
	}
	// A row commits late with a created_at older than the recorded boundary.
	fake.rows = append(fake.rows, eventsTestRow{"late", "2026-10-31 09:30:00"})

	if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
		t.Fatalf("incremental export: %v", err)
	}
	if bound, ok := eventsQueryBound(rowQueries(fake.queries)[2]); !ok || bound != "2026-10-31 10:01:00" { // the full pass walks two statements first
		t.Errorf("the incremental export read from bound %q (bounded %v), want 2026-10-31 10:01:00", bound, ok)
	}
	if got := eventsExportIDs(t, dbDir); slices.Contains(got, "late") {
		t.Errorf("the incremental export holds %v, want the late row left to the full pass", got)
	}

	clk.Advance(eventsFullExportEvery)
	if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
		t.Fatalf("daily export: %v", err)
	}
	if bound, ok := eventsQueryBound(rowQueries(fake.queries)[3]); ok { // after the full pass's two statements and the incremental one
		t.Errorf("the daily export read from bound %q, want the whole table", bound)
	}
	want := []string{"late", "e1", "e2"}
	if got := eventsExportIDs(t, dbDir); !slices.Equal(got, want) {
		t.Errorf("the export holds %v after the full pass, want %v", got, want)
	}
}

// TestEventsExportBoundaryCoversTheRunAcrossShards: the rows sharing the
// newest created_at can fill a shard and continue into the one before it, and
// the boundary must name all of them, or the next append adds them a second
// time (gt-l7eeb).
func TestEventsExportBoundaryCoversTheRunAcrossShards(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	row := func(id, at string) json.RawMessage {
		return json.RawMessage(`{"id":"` + id + `","created_at":"` + at + `","payload":"` + strings.Repeat("x", 120) + `"}`)
	}
	// Cut at 150 bytes: every row lands in a shard of its own, so the rows of
	// the newest second run across all of them.
	if _, err := writeTableShards(dir, "events", []json.RawMessage{
		row("e1", "2026-10-31 10:01:00"),
		row("e2a", "2026-10-31 10:02:00"),
		row("e2b", "2026-10-31 10:02:00"),
	}, 150); err != nil {
		t.Fatalf("writing the export: %v", err)
	}

	boundary, ids, err := eventsExportBoundary(dir)
	if err != nil {
		t.Fatalf("eventsExportBoundary: %v", err)
	}
	if boundary != "2026-10-31 10:02:00" {
		t.Errorf("boundary = %q, want 2026-10-31 10:02:00", boundary)
	}
	slices.Sort(ids)
	if want := []string{"e2a", "e2b"}; !slices.Equal(ids, want) {
		t.Errorf("boundary ids = %v, want every row of that second %v", ids, want)
	}
}

// TestExportAllEventsIsPaged: a full export reads the events table through the
// page query and never the whole-table one, and a read or a state write that
// fails is an error. Only a pass that finishes is sampled.
func TestExportAllEventsIsPaged(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name        string
		readErr     error
		ops         eventsExportOps
		wantErr     bool
		wantSampled bool
	}{
		{name: "a finished read", ops: osEventsExportOps(), wantSampled: true},
		{name: "a state that cannot be written", ops: eventsOpsWithRename(errors.New("the state cannot be replaced")), wantErr: true, wantSampled: false},
		{name: "a page that fails", ops: osEventsExportOps(), readErr: errors.New("the read was cut off"), wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _ := backupTestDaemon(t)
			clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
			d.clock = clk
			fake := &eventsTableFake{rows: []eventsTestRow{{"e1", "2026-10-31 10:00:00"}, {"e2", "2026-10-31 10:01:00"}}}
			table := fake.exporter(t, nil)
			// Every read takes time on the daemon clock: a sample needs it.
			read := jsonlTableExporter(func(name string, q beadsql.Query, dir, dataDir string, budget time.Duration) (int, error) {
				clk.Advance(time.Second)
				return table(name, q, dir, dataDir, budget)
			})
			if tt.readErr != nil {
				// The last-row and size reads succeed so the events page read is the one that fails.
				read = func(name string, q beadsql.Query, dir, dataDir string, budget time.Duration) (int, error) {
					clk.Advance(time.Second)
					if name == eventsSizesTable || name == "event_last" {
						return table(name, q, dir, dataDir, budget)
					}
					text, err := q.Inline()
					if err != nil {
						t.Fatalf("events query: %v", err)
					}
					fake.queries = append(fake.queries, text)
					return 0, tt.readErr
				}
			}
			dir := t.TempDir()

			n, err := d.exportAllEventsToJsonlWith(tt.ops, "hq", dir, t.TempDir(), time.Minute, read)

			if (err != nil) != tt.wantErr {
				t.Fatalf("export = (%d, %v), want an error: %v", n, err, tt.wantErr)
			}
			// The page's row read walks after the keyset, then re-reads the tie at the page's end.
			want := []string{mustInline(t, beadsql.BackupEventsAfterCut("hq", "", len(fake.rows)))}
			if tt.readErr == nil {
				want = append(want, mustInline(t, beadsql.BackupEventsGroupCut("hq", "2026-10-31 10:01:00", "", 1)))
			}
			if got := rowQueries(fake.queries); !slices.Equal(got, want) {
				t.Errorf("the export asked %q, want the first page only %q", got, want)
			}
			if _, _, sampled := d.jsonlRates.PerRow("hq", "events"); sampled != tt.wantSampled {
				t.Errorf("events sampled = %v, want %v", sampled, tt.wantSampled)
			}
			state, stateErr := readEventsExportState(dir)
			if tt.wantErr {
				if stateErr == nil {
					t.Errorf("a failed export recorded the state %+v", *state)
				}
				return
			}
			if stateErr != nil || n != 2 || state.Rows != 2 {
				t.Errorf("export = %d rows, state %+v (%v), want 2 rows recorded", n, state, stateErr)
			}
		})
	}
}

// TestExportAllEventsPagedState: a full export read in pages records the state
// the next append resumes from. The last two rows share a created_at and the
// page boundary falls between them, so the boundary run is split across two
// pages: the state must still hold every row and both boundary ids, and the
// incremental cycle after it must append only the rows newer than the boundary
// (gt-hlyx5t).
func TestExportAllEventsPagedState(t *testing.T) {
	t.Parallel()
	// One row more than a page, so the full export reads two pages.
	n := eventsFullPageRows + 1
	base := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	stamp := func(sec int) string { return base.Add(time.Duration(sec) * time.Second).Format("2006-01-02 15:04:05") }
	uuid := func(i int) string { return fmt.Sprintf("00000000-0000-0000-0000-%012d", i) }
	var rows []eventsTestRow
	var wantIDs []string
	for i := range n {
		sec := i
		if i == n-1 {
			sec = n - 2 // the last two rows share a created_at
		}
		rows = append(rows, eventsTestRow{uuid(i), stamp(sec)})
		wantIDs = append(wantIDs, uuid(i))
	}

	d, _ := backupTestDaemon(t)
	clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 16, 0, 0, 0, time.UTC))
	d.clock = clk
	fake := &eventsTableFake{rows: rows}
	d.jsonlTableExportFn = fake.exporter(t, nil)
	gitRepo := t.TempDir()
	dbDir := filepath.Join(gitRepo, "hq")
	dataDir := t.TempDir()

	got, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false) // no state yet: the paged full export
	if err != nil {
		t.Fatalf("full export: %v", err)
	}
	if got != n {
		t.Errorf("full export count = %d, want %d", got, n)
	}
	if len(rowQueries(fake.queries)) != 3 { // two pages: the tie at page 1's end, then page 2's group
		t.Fatalf("the full export read %d statements, want 3", len(rowQueries(fake.queries)))
	}
	state, err := readEventsExportState(dbDir)
	if err != nil {
		t.Fatalf("reading the state: %v", err)
	}
	if state.Rows != n {
		t.Errorf("state.Rows = %d, want the %d rows written", state.Rows, n)
	}
	if !state.FullExportedAt.Equal(clk.Now()) {
		t.Errorf("state.FullExportedAt = %v, want the daemon clock %v", state.FullExportedAt, clk.Now())
	}
	if want := stamp(n - 2); state.LastCreatedAt != want {
		t.Errorf("state.LastCreatedAt = %q, want the shared stamp %q", state.LastCreatedAt, want)
	}
	boundaryIDs := slices.Clone(state.BoundaryIDs)
	slices.Sort(boundaryIDs)
	if want := []string{uuid(n - 2), uuid(n - 1)}; !slices.Equal(boundaryIDs, want) {
		t.Errorf("state.BoundaryIDs = %v, want both rows of the shared stamp %v", boundaryIDs, want)
	}
	if got := eventsExportIDs(t, dbDir); !slices.Equal(got, wantIDs) {
		t.Fatalf("the full export holds %d rows in order, want the %d written once each", len(got), len(wantIDs))
	}

	// Two rows newer than the boundary: the next cycle appends only them.
	fake.rows = append(fake.rows, eventsTestRow{uuid(n), stamp(n + 1)}, eventsTestRow{uuid(n + 1), stamp(n + 2)})
	wantIDs = append(wantIDs, uuid(n), uuid(n+1))
	if _, err := d.exportDatabaseToJsonl("hq", gitRepo, dataDir, false); err != nil {
		t.Fatalf("incremental export: %v", err)
	}
	if len(rowQueries(fake.queries)) != 4 { // three full-pass statements, then the incremental read
		t.Fatalf("the cycles read %d queries, want 3 full-pass statements then 1 incremental read", len(rowQueries(fake.queries)))
	}
	if bound, ok := eventsQueryBound(rowQueries(fake.queries)[3]); !ok || bound != stamp(n-2) {
		t.Errorf("the incremental read came from bound %q (bounded %v), want the boundary %q", bound, ok, stamp(n-2))
	}
	if got := eventsExportIDs(t, dbDir); !slices.Equal(got, wantIDs) {
		t.Errorf("after the incremental cycle the export holds %d rows, want every row once: %d", len(got), len(wantIDs))
	}
	state, err = readEventsExportState(dbDir)
	if err != nil {
		t.Fatalf("reading the state after the incremental cycle: %v", err)
	}
	if state.Rows != len(wantIDs) || state.LastCreatedAt != stamp(n+2) || !slices.Equal(state.BoundaryIDs, []string{uuid(n + 1)}) {
		t.Errorf("state after the incremental cycle = rows %d, boundary %q %v; want rows %d, boundary %q [%s]",
			state.Rows, state.LastCreatedAt, state.BoundaryIDs, len(wantIDs), stamp(n+2), uuid(n+1))
	}
}

// TestExportAllEventsFailedPageWritesNoState: a full paged export whose second
// page fails returns the error and records no boundary. A partial file with a
// boundary recorded would be appended to as if it were whole, and a state the
// failed export never wrote must be left as it was (gt-m4rb7x).
func TestExportAllEventsFailedPageWritesNoState(t *testing.T) {
	t.Parallel()
	// One row more than a page: the first page fills, so a second is read.
	n := eventsFullPageRows + 1
	base := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	rows := make([]eventsTestRow, n)
	for i := range rows {
		rows[i] = eventsTestRow{
			id:        fmt.Sprintf("00000000-0000-0000-0000-%012d", i),
			createdAt: base.Add(time.Duration(i) * time.Second).Format("2006-01-02 15:04:05"),
		}
	}
	prior := eventsExportState{
		Version:        eventsExportStateVersion,
		LastCreatedAt:  "2026-10-30 09:00:00",
		BoundaryIDs:    []string{"00000000-0000-0000-0000-000000000999"},
		Rows:           7,
		FullExportedAt: time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC),
	}
	for _, tt := range []struct {
		name  string
		prior *eventsExportState
	}{
		{name: "a fresh export"},
		{name: "a recorded state", prior: &prior},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _ := backupTestDaemon(t)
			d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 16, 0, 0, 0, time.UTC))
			fake := &eventsTableFake{rows: rows}
			table := fake.exporter(t, nil)
			dir := t.TempDir()
			want := ""
			if tt.prior != nil {
				if err := writeEventsExportState(dir, *tt.prior); err != nil {
					t.Fatalf("recording the prior state: %v", err)
				}
				data, err := os.ReadFile(eventsExportStatePath(dir))
				if err != nil {
					t.Fatalf("reading the prior state: %v", err)
				}
				want = string(data)
			}
			pages := 0
			read := func(name string, q beadsql.Query, readDir, dataDir string, budget time.Duration) (int, error) {
				pages++
				if pages == 2 {
					return 0, errors.New("the second page was cut off")
				}
				return table(name, q, readDir, dataDir, budget)
			}

			got, err := d.exportAllEventsToJsonlWith(osEventsExportOps(), "hq", dir, t.TempDir(), time.Minute, read)

			if err == nil {
				t.Fatalf("a failed second page exported %d rows with no error", got)
			}
			if pages != 2 {
				t.Fatalf("the export read %d pages, want the second one to fail", pages)
			}
			data, readErr := os.ReadFile(eventsExportStatePath(dir))
			if tt.prior == nil {
				if !errors.Is(readErr, os.ErrNotExist) {
					t.Errorf("a failed export left the state %q (%v), want no state file", data, readErr)
				}
				return
			}
			if readErr != nil {
				t.Fatalf("reading the state after the failed export: %v", readErr)
			}
			if string(data) != want {
				t.Errorf("a failed export rewrote the state as %q, want the prior state %q", data, want)
			}
		})
	}
}

// bigEventRows is n events rows one second apart.
func bigEventRows(n int) []eventsTestRow {
	base := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	rows := make([]eventsTestRow, n)
	for i := range rows {
		rows[i] = eventsTestRow{fmt.Sprintf("e%03d", i), base.Add(time.Duration(i) * time.Second).Format("2006-01-02 15:04:05")}
	}
	return rows
}

// TestExportEventsCutsShardsAtEightMiB: both events writers cut at 8 MiB and cut
// the same rows into the same shards (gt-086stn).
func TestExportEventsCutsShardsAtEightMiB(t *testing.T) {
	t.Parallel()
	all := bigEventRows(140)
	d, _ := backupTestDaemon(t)
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
	fake := &eventsTableFake{rows: all, padBytes: 64 * 1024}
	d.jsonlTableExportFn = fake.exporter(t, nil)
	export := func(gitRepo string) []string {
		t.Helper()
		if _, err := d.exportDatabaseToJsonl("hq", gitRepo, t.TempDir(), false); err != nil {
			t.Fatalf("export: %v", err)
		}
		paths, err := jsonlShardPaths(filepath.Join(gitRepo, "hq"), "events")
		if err != nil {
			t.Fatal(err)
		}
		var bodies []string
		for _, path := range paths {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(body) > jsonlEventsShardMaxBytes {
				t.Errorf("%s is over the 8 MiB events cap", filepath.Base(path))
			}
			bodies = append(bodies, string(body))
		}
		return bodies
	}
	full := export(t.TempDir())
	incRepo := t.TempDir()
	fake.rows = all[:70]
	export(incRepo)
	fake.rows = all
	if appended := export(incRepo); len(full) < 2 || !slices.Equal(full, appended) {
		t.Fatalf("the full export cut %d shards and the incremental %d, want at least two, cut the same", len(full), len(appended))
	}
}

// TestExportEventsAppendsOntoAnOverCapShard: a last shard over the new cap takes
// no more rows: the next append re-cuts it and writes a new shard (gt-086stn).
func TestExportEventsAppendsOntoAnOverCapShard(t *testing.T) {
	t.Parallel()
	rows := bigEventRows(140)
	payload := strings.Repeat("x", 64*1024)
	var raw []json.RawMessage
	for _, row := range rows {
		raw = append(raw, json.RawMessage(`{"id":"`+row.id+`","created_at":"`+row.createdAt+`","payload":"`+payload+`"}`))
	}
	gitRepo := t.TempDir()
	dbDir := filepath.Join(gitRepo, "hq")
	if err := os.MkdirAll(dbDir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := writeTableShards(dbDir, "events", raw, jsonlShardMaxBytes); err != nil {
		t.Fatal(err)
	}
	first, err := jsonlShardPaths(dbDir, "events")
	if err != nil || len(first) != 1 {
		t.Fatalf("the fixture wrote %d shard(s) (%v), want one", len(first), err)
	}
	if fi, err := os.Stat(first[0]); err != nil || fi.Size() <= jsonlEventsShardMaxBytes {
		t.Fatalf("the fixture shard is not over the cap (%v)", err)
	}
	last, now := rows[len(rows)-1], time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC)
	state := eventsExportState{Version: eventsExportStateVersion, LastCreatedAt: last.createdAt, BoundaryIDs: []string{last.id}, Rows: len(rows), FullExportedAt: now}
	if err := writeEventsExportState(dbDir, state); err != nil {
		t.Fatal(err)
	}
	d, _ := backupTestDaemon(t)
	d.clock = clockwork.NewFakeClockAt(now)
	d.jsonlTableExportFn = (&eventsTableFake{rows: append(rows, eventsTestRow{"e140", "2026-10-31 10:04:59"}), padBytes: 64 * 1024}).exporter(t, nil)
	if _, err := d.exportDatabaseToJsonl("hq", gitRepo, t.TempDir(), false); err != nil {
		t.Fatalf("append: %v", err)
	}
	paths, err := jsonlShardPaths(dbDir, "events")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, row := range rows {
		want = append(want, row.id)
	}
	if got := eventsExportIDs(t, dbDir); len(paths) < 2 || !slices.Equal(got, append(want, "e140")) {
		t.Errorf("the export holds %d shard(s) and %v, want a new shard with every row once", len(paths), got)
	}
}
