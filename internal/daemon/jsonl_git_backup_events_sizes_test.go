package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// TestEventsPageSizesReader: the sizes read exports the size query under event_sizes and returns value_bytes in order (gt-wmmkb0).
func TestEventsPageSizesReader(t *testing.T) {
	t.Parallel()
	const bound, id = "2026-10-30 10:00:00", "11111111-1111-1111-1111-111111111111"
	d, exportDir := eventsPageReaderDaemon(t)
	body := `{"id":"e1","created_at":"2026-12-25 02:00:00","value_bytes":"2"}
{"id":"e2","created_at":"2026-10-31 10:00:00","value_bytes":10}
{"id":"e3","created_at":"2026-10-31 10:00:01","value_bytes":400}
{"id":"e4","created_at":"2026-10-31 10:00:01","value_bytes":0}`
	var table, stage, query string
	export := func(name string, q beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
		table, stage = name, dir
		inline, err := q.Inline()
		if err != nil {
			return 0, err
		}
		query = inline
		return 4, os.WriteFile(filepath.Join(dir, "event_sizes.jsonl"), []byte(body), 0644)
	}
	sizes, err := d.eventsPageSizesReader("gt", "/data", time.Minute, export)(bound, id, 4)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if want := []int64{2, 10, 400, 0}; !slices.Equal(sizes, want) {
		t.Errorf("sizes = %v, want %v", sizes, want)
	}
	want, err := beadsql.BackupEventsGroupSizes("gt", bound, id, 4).Inline()
	if err != nil {
		t.Fatal(err)
	}
	if table != "event_sizes" || query != want {
		t.Errorf("exporter got table %q query %q, want event_sizes and %q", table, query, want)
	}
	if wantParent := filepath.Join(exportDir, eventsIncomingDir); filepath.Dir(stage) != wantParent {
		t.Errorf("stage parent = %s, want %s", filepath.Dir(stage), wantParent)
	}
	if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the stage %s survived the read: %v", stage, err)
	}
}

// TestEventsPageSizesReaderKeyset: only the After and Group statements are sent, in (created_at, id) order, and a failed statement names the database (gt-5iqgeb).
func TestEventsPageSizesReaderKeyset(t *testing.T) {
	t.Parallel()
	const t2 = "2026-10-31 10:00:01"
	fake := &eventsTableFake{
		rows:   []eventsTestRow{{"a", "2026-10-31 10:00:00"}, {"b", t2}, {"c", t2}},
		values: map[string]eventsValues{"a": {oldValue: "12345"}, "b": {oldValue: strings.Repeat("x", 11)}, "c": {oldValue: strings.Repeat("y", 7)}},
	}
	d, _ := eventsPageReaderDaemon(t)
	sizes, err := d.eventsPageSizesReader("gt", "/data", time.Minute, fake.exporter(t, nil))("", "", 2)
	if err != nil || !slices.Equal(sizes, []int64{5, 11}) {
		t.Fatalf("sizes = %v, %v; want [5 11] in (created_at, id) order", sizes, err)
	}
	after := mustInline(t, beadsql.BackupEventsAfterSizes("gt", "", 2))
	group := mustInline(t, beadsql.BackupEventsGroupSizes("gt", t2, "", 1))
	if got := fake.queries; len(got) != 2 || got[0] != after || got[1] != group {
		t.Errorf("statements = %q, want only %q and %q", got, after, group)
	}
	boom := errors.New("the dolt read timed out")
	fail := func(string, beadsql.Query, string, string, time.Duration) (int, error) { return 0, boom }
	_, err = d.eventsPageSizesReader("gt", "/data", time.Minute, fail)("", "", 2)
	if err == nil || !errors.Is(err, boom) || !strings.Contains(err.Error(), "gt") {
		t.Errorf("error = %v, want one wrapping %v that names the database", err, boom)
	}
}

func TestParseEventSizesRefusesNonObjectRows(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"[1]", "null"} {
		if _, err := parseEventSizes([]string{line}); err == nil {
			t.Errorf("parseEventSizes(%q) succeeded, want an error", line)
		}
	}
}

// TestReadEventsPageSizesRefusals: every refusal names the database and the events table (gt-wmmkb0).
func TestReadEventsPageSizesRefusals(t *testing.T) {
	t.Parallel()
	boom := errors.New("the dolt read timed out")
	write := func(body string) jsonlTableExporter {
		return func(_ string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
			return 1, os.WriteFile(filepath.Join(dir, "event_sizes.jsonl"), []byte(body), 0644)
		}
	}
	fail := func(string, beadsql.Query, string, string, time.Duration) (int, error) { return 0, boom }
	noWrite := func(string, beadsql.Query, string, string, time.Duration) (int, error) { return 1, nil }
	valued := func(value string) jsonlTableExporter {
		return write(`{"id":"e1","created_at":"2026-10-31 10:00:00","value_bytes":` + value + `}`)
	}
	for _, tc := range []struct {
		name, db string
		export   jsonlTableExporter
		err      error
		block    bool
		found    string
	}{
		{"a failed export", "gt", fail, boom, false, ""},
		{"a row without value_bytes", "gt", write(`{"id":"e1","created_at":"2026-10-31 10:00:00"}`), nil, false, "missing"},
		{"a bad database name", "../gt", write(`{"value_bytes":1}`), nil, false, ""},
		{"an export reporting rows it did not write", "gt", noWrite, nil, false, ""},
		{"a stage that cannot be listed", "gt", func(_ string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
			return 1, os.RemoveAll(dir)
		}, nil, false, ""},
		{"an unreadable shard", "gt", func(_ string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
			return 1, os.Mkdir(filepath.Join(dir, "event_sizes.jsonl"), 0755)
		}, nil, false, ""},
		{"an incoming directory in the way", "gt", write(`{"value_bytes":1}`), nil, true, ""},
		{"a fraction", "gt", valued(`2.5`), nil, false, "number"},
		{"a non-numeric string", "gt", valued(`"abc"`), nil, false, "string"},
		{"a string with a JSON-only escape", "gt", valued(`"a\/b"`), nil, false, "string"},
		{"an object", "gt", valued(`{}`), nil, false, "object"},
		{"an array", "gt", valued(`[]`), nil, false, "array"},
		{"a null value", "gt", valued(`null`), nil, false, "null"},
		{"a row that is not an object", "gt", write(`[1]`), nil, false, ""},
		{"a null row", "gt", write(`null`), nil, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, exportDir := eventsPageReaderDaemon(t)
			if tc.block {
				if err := os.MkdirAll(exportDir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(exportDir, eventsIncomingDir), []byte("in the way"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			_, err := d.eventsPageSizesReader(tc.db, "/data", time.Minute, tc.export)("", "", 3)
			if err == nil || (tc.err != nil && !errors.Is(err, tc.err)) {
				t.Fatalf("read error = %v, want an error wrapping %v", err, tc.err)
			}
			if !strings.Contains(err.Error(), tc.db) || !strings.Contains(err.Error(), "events table") {
				t.Errorf("error %q does not name %q and the events table", err, tc.db)
			}
			if tc.found != "" && !strings.Contains(err.Error(), tc.found) {
				t.Errorf("error %q does not name the found %q", err, tc.found)
			}
		})
	}
}

type eventsChunkCase struct {
	sizes    []int64
	maxBytes int64
	want     []int
}

// TestPlanEventsChunks: each chunk stays at or under maxBytes in row order, and no rows give no chunk (gt-hqzxsa).
func TestPlanEventsChunks(t *testing.T) {
	t.Parallel()
	for _, tc := range []eventsChunkCase{
		{nil, 1000, nil},
		{[]int64{400, 600, 300, 300, 300, 300, 300}, 1000, []int{2, 3, 2}},
		{[]int64{400, 601}, 1000, []int{1, 1}},
	} {
		got := planEventsChunks(tc.sizes, tc.maxBytes)
		if !slices.Equal(got, tc.want) {
			t.Errorf("planEventsChunks(%v, %d) = %v, want %v", tc.sizes, tc.maxBytes, got, tc.want)
		}
	}
}

// TestPlanEventsChunksOversizeRow: an oversize row is a chunk of one row and every row is in exactly one chunk (gt-hqzxsa).
func TestPlanEventsChunksOversizeRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []eventsChunkCase{
		{[]int64{200, 300, 1001, 200, 300}, 1000, []int{2, 1, 2}},
		{[]int64{1001, 200, 1001}, 1000, []int{1, 1, 1}},
	} {
		got := planEventsChunks(tc.sizes, tc.maxBytes)
		if !slices.Equal(got, tc.want) {
			t.Fatalf("planEventsChunks(%v, %d) = %v, want %v", tc.sizes, tc.maxBytes, got, tc.want)
		}
		total := 0
		for _, rows := range got {
			total += rows
		}
		if total != len(tc.sizes) {
			t.Errorf("chunks %v of %v cover %d rows, want %d", got, tc.sizes, total, len(tc.sizes))
		}
	}
}

type eventsChunkCall struct {
	afterCreatedAt, afterID string
	limit                   int
}

func eventsChunkRows(n int) []json.RawMessage {
	var rows []json.RawMessage
	for i := 1; i <= n; i++ {
		rows = append(rows, json.RawMessage(fmt.Sprintf(`{"id":"e%d","created_at":"2026-10-31 10:00:%02d"}`, i, i)))
	}
	return rows
}

// TestReadEventsChunks: each chunk reads after the row before it, every row comes back once in order, and no chunks read nothing (gt-zkz0g3).
func TestReadEventsChunks(t *testing.T) {
	t.Parallel()
	const at2, at4, at5 = "2026-10-31 10:00:02", "2026-10-31 10:00:04", "2026-10-31 10:00:05"
	for _, tc := range []struct {
		name                    string
		chunks                  []int
		afterCreatedAt, afterID string
		from, to                int // the rows wanted, as rows[from:to]
		calls                   []eventsChunkCall
	}{
		{"no chunks read nothing", nil, "", "", 0, 0, nil},
		{"each chunk reads after the row before it", []int{2, 3, 1}, "", "", 0, 6,
			[]eventsChunkCall{{"", "", 2}, {at2, "e2", 3}, {at5, "e5", 1}}},
		{"the first chunk reads after the given keyset", []int{2, 2}, at2, "e2", 2, 6,
			[]eventsChunkCall{{at2, "e2", 2}, {at4, "e4", 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows := eventsChunkRows(6)
			var calls []eventsChunkCall
			read := func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error) {
				calls = append(calls, eventsChunkCall{afterCreatedAt, afterID, limit})
				start, _ := strconv.Atoi(strings.TrimPrefix(afterID, "e")) // "" starts at row 0
				return rows[start:min(start+limit, len(rows))], nil
			}
			got, err := readEventsChunks(tc.chunks, tc.afterCreatedAt, tc.afterID, read)
			if err != nil {
				t.Fatalf("readEventsChunks: %v", err)
			}
			if want := fmt.Sprintf("%s", rows[tc.from:tc.to]); fmt.Sprintf("%s", got) != want {
				t.Errorf("rows = %s, want %s", got, want)
			}
			if !slices.Equal(calls, tc.calls) {
				t.Errorf("readPage calls = %+v, want %+v", calls, tc.calls)
			}
		})
	}
}

// TestReadEventsChunksRefusals: an empty, short or long chunk, a failed read and a last row that is not an events row are refused, naming the cause (gt-zkz0g3).
func TestReadEventsChunksRefusals(t *testing.T) {
	t.Parallel()
	boom := errors.New("the dolt read timed out")
	page := func(rows []json.RawMessage, err error) func(string, string, int) ([]json.RawMessage, error) {
		return func(string, string, int) ([]json.RawMessage, error) { return rows, err }
	}
	for _, tc := range []struct {
		name   string
		chunks []int
		read   func(string, string, int) ([]json.RawMessage, error)
		err    error
		want   string
	}{
		{"an empty chunk", []int{0}, page(nil, nil), nil, "cannot be read"},
		{"a short chunk", []int{3}, page(eventsChunkRows(1), nil), nil, "planned 3 rows, read 1"},
		{"a long chunk", []int{1}, page(eventsChunkRows(2), nil), nil, "planned 1 rows, read 2"},
		{"a failed read", []int{2}, page(nil, boom), boom, "reading events chunk 0"},
		{"a last row that is not an events row", []int{1}, page([]json.RawMessage{json.RawMessage("nope")}, nil), nil, "the page's last row"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := readEventsChunks(tc.chunks, "", "", tc.read)
			if err == nil || (tc.err != nil && !errors.Is(err, tc.err)) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v; want one naming %q and wrapping %v", err, tc.want, tc.err)
			}
		})
	}
}

// eventsBytesPage serves eventsChunkRows(n) after the keyset it is given and records each read.
func eventsBytesPage(n int, calls *[]eventsChunkCall) func(string, string, int) ([]json.RawMessage, error) {
	rows := eventsChunkRows(n)
	return func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error) {
		*calls = append(*calls, eventsChunkCall{afterCreatedAt, afterID, limit})
		start, _ := strconv.Atoi(strings.TrimPrefix(afterID, "e"))
		return rows[start:min(start+limit, len(rows))], nil
	}
}

// TestReadEventsPageByBytes: a page of large rows is read in more than one call, every row comes back once in order, and nothing is logged (gt-ca3dhy).
func TestReadEventsPageByBytes(t *testing.T) {
	t.Parallel()
	var calls []eventsChunkCall
	reads := 0
	sizes := func() ([]int64, error) { reads++; return []int64{400, 400, 400, 400, 400, 400}, nil }
	logf := func(string, ...any) { t.Error("a row within the bound was logged") }
	got, err := readEventsPageByBytes(sizes, eventsBytesPage(6, &calls), "", "", 1000, logf)
	if err != nil || fmt.Sprintf("%s", got) != fmt.Sprintf("%s", eventsChunkRows(6)) {
		t.Fatalf("rows = %s, error %v; want every row of the page", got, err)
	}
	if want := []eventsChunkCall{{"", "", 2}, {"2026-10-31 10:00:02", "e2", 2}, {"2026-10-31 10:00:04", "e4", 2}}; !slices.Equal(calls, want) || reads != 1 {
		t.Errorf("readPage calls = %+v after %d size reads, want %+v after 1", calls, reads, want)
	}
}

// TestReadEventsPageByBytesOversizeRow: a row over maxBytes is read alone, returned once and logged once with its bytes and the bound, and the read ends after it (gt-ca3dhy).
func TestReadEventsPageByBytesOversizeRow(t *testing.T) {
	t.Parallel()
	var calls []eventsChunkCall
	var logged []string
	logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	sizes := func() ([]int64, error) { return []int64{200, 1001, 200}, nil }
	got, err := readEventsPageByBytes(sizes, eventsBytesPage(3, &calls), "", "", 1000, logf)
	if err != nil || fmt.Sprintf("%s", got) != fmt.Sprintf("%s", eventsChunkRows(3)) {
		t.Fatalf("rows = %s, error %v; want every row of the page once", got, err)
	}
	if want := []eventsChunkCall{{"", "", 1}, {"2026-10-31 10:00:01", "e1", 1}, {"2026-10-31 10:00:02", "e2", 1}}; !slices.Equal(calls, want) {
		t.Errorf("readPage calls = %+v, want %+v", calls, want)
	}
	if want := []string{"events table: a row of 1001 bytes is over the 1000 byte bound and is read alone"}; !slices.Equal(logged, want) {
		t.Errorf("logged %q, want %q", logged, want)
	}
}

// TestReadEventsPageByBytesSizeError: a failed size read, a negative size or a bound under one byte is refused naming the events table, and no sizes is an empty page; no refusal reads a page (gt-ca3dhy).
func TestReadEventsPageByBytesSizeError(t *testing.T) {
	t.Parallel()
	boom := errors.New("the dolt read timed out")
	for _, tc := range []struct {
		name     string
		sizes    []int64
		err      error
		maxBytes int64
	}{
		{"a failed size read", nil, boom, 1000},
		{"a negative size", []int64{200, -1}, nil, 1000},
		{"a bound under one byte", []int64{200}, nil, 0},
	} {
		var calls []eventsChunkCall
		sizes := func() ([]int64, error) { return tc.sizes, tc.err }
		_, err := readEventsPageByBytes(sizes, eventsBytesPage(2, &calls), "", "", tc.maxBytes, func(string, ...any) {})
		if err == nil || (tc.err != nil && !errors.Is(err, tc.err)) || !strings.Contains(err.Error(), "events table") || len(calls) != 0 {
			t.Errorf("%s: error = %v after %d page reads, want one naming the events table and wrapping %v, with no page read", tc.name, err, len(calls), tc.err)
		}
	}
	var calls []eventsChunkCall
	got, err := readEventsPageByBytes(func() ([]int64, error) { return nil, nil }, eventsBytesPage(2, &calls), "", "", 1000, func(string, ...any) {})
	if err != nil || len(got) != 0 || len(calls) != 0 {
		t.Errorf("no sizes gave %v, error %v and %d page reads; want an empty page and none", got, err, len(calls))
	}
}
