package metrics

import (
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

// These tests build the archive the export writes: one gzip CSV per database
// with the events header and one row per event.

// eventsArchiveHeader is the header the export writes, in order.
var eventsArchiveHeader = []string{"issue_id", "event_type", "actor", "old_value", "new_value", "comment", "created_at", "id"}

// archiveRow is one archive record with the fields the tests set; comment stays
// empty, and the id is derived from the row so every distinct event has its own
// key, as the export gives each row one. Two identical rows in two files then
// carry the same id, which is the repeat the loader counts once.
func archiveRow(issue, kind, actor, oldValue, newValue, createdAt string) []string {
	return []string{issue, kind, actor, oldValue, newValue, "", createdAt, archiveRowID(issue, kind, actor, oldValue, newValue, createdAt)}
}

// archiveRowID derives a fixture row's event id from its own fields.
func archiveRowID(issue, kind, actor, oldValue, newValue, createdAt string) string {
	return strings.Join([]string{issue, kind, actor, oldValue, newValue, createdAt}, "|")
}

// eventsArchive builds one gzip CSV from rows.
func eventsArchive(t *testing.T, rows [][]string) []byte {
	t.Helper()
	return eventsArchiveWithHeader(t, eventsArchiveHeader, rows)
}

// eventsArchiveWithHeader builds one gzip CSV whose header is header, so a test
// can drop a column the rollup needs.
func eventsArchiveWithHeader(t *testing.T, header []string, rows [][]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	w := csv.NewWriter(zw)
	if err := w.Write(header); err != nil {
		t.Fatalf("write header: %v", err)
	}
	for _, row := range rows {
		if err := w.Write(row); err != nil {
			t.Fatalf("write row: %v", err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		t.Fatalf("flush rows: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

// gzipText builds a gzip blob from raw CSV text, so a test can write a record
// encoding/csv refuses to produce.
func gzipText(t *testing.T, text string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(text)); err != nil {
		t.Fatalf("write gzip: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

// eventsFS is an archive directory whose files are the given gzip blobs.
func eventsFS(dir string, files map[string][]byte) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, data := range files {
		fsys[dir+"/"+name] = &fstest.MapFile{Data: data}
	}
	return fsys
}

// findBeadChange returns the row for database and issue.
func findBeadChange(t *testing.T, rows []BeadChangeRow, database, issue string) BeadChangeRow {
	t.Helper()
	for _, row := range rows {
		if row.Database == database && row.IssueID == issue {
			return row
		}
	}
	t.Fatalf("no row for %s/%s in %+v", database, issue, rows)
	return BeadChangeRow{}
}

func TestBeadChangesCountsEventTypesPerBead(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-a", "created", "alice", "", `{"title":"a"}`, "2026-10-01T10:00:00Z"),
			archiveRow("gt-a", "updated", "alice", `{"description":"d"}`, `{"assignee":"bob"}`, "2026-10-01T10:10:00Z"),
			archiveRow("gt-a", "label_added", "carol", "", "handoff", "2026-10-01T10:20:00Z"),
			archiveRow("gt-a", "label_added", "carol", "", "x", "2026-10-01T10:21:00Z"),
			archiveRow("gt-a", "label_removed", "carol", "x", "", "2026-10-01T10:22:00Z"),
			archiveRow("gt-a", "claimed", "bob", "", "", "2026-10-01T10:30:00Z"),
			archiveRow("gt-a", "closed", "bob", "in_progress", "closed", "2026-10-01T12:00:00Z"),
			archiveRow("gt-a", "reopened", "dan", "closed", "open", "2026-10-01T13:00:00Z"),
			archiveRow("gt-b", "created", "erin", "", `{"title":"b"}`, "2026-10-02T00:00:00Z"),
			archiveRow("gt-b", "updated", "erin", `{"description":"e"}`, `{"priority":1}`, "2026-10-02T00:05:00Z"),
		}),
		"events-town.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-a", "created", "frank", "", `{"title":"a"}`, "2026-10-01T08:00:00Z"),
			archiveRow("gt-a", "updated", "frank", `{"description":"f"}`, `{"priority":2}`, "2026-10-01T09:00:00Z"),
			archiveRow("gt-a", "label_added", "frank", "", "bug", "2026-10-01T09:30:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if dropped.Count() != 0 {
		t.Fatalf("dropped %d rows, want none: %+v", dropped.Count(), dropped.Items)
	}
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want 3: %+v", len(rows), rows)
	}

	gastownA := findBeadChange(t, rows, "gastown", "gt-a")
	if gastownA.UpdateCount != 1 || gastownA.TextUpdateCount != 0 {
		t.Errorf("gt-a updates = %d, text updates = %d, want 1 and 0", gastownA.UpdateCount, gastownA.TextUpdateCount)
	}
	if gastownA.LabelAddedCount != 2 || gastownA.LabelRemovedCount != 1 {
		t.Errorf("gt-a labels added = %d, removed = %d, want 2 and 1", gastownA.LabelAddedCount, gastownA.LabelRemovedCount)
	}
	if gastownA.ReopenedCount != 1 {
		t.Errorf("gt-a reopened = %d, want 1", gastownA.ReopenedCount)
	}
	if gastownA.ClaimedAt != "2026-10-01T10:30:00Z" {
		t.Errorf("gt-a claimed_at = %q, want the first claimed event", gastownA.ClaimedAt)
	}
	if gastownA.ClosedAt != "2026-10-01T12:00:00Z" {
		t.Errorf("gt-a closed_at = %q, want the closed event", gastownA.ClosedAt)
	}
	if gastownA.DistinctActorCount != 4 {
		t.Errorf("gt-a distinct actors = %d, want alice, carol, bob and dan", gastownA.DistinctActorCount)
	}

	gastownB := findBeadChange(t, rows, "gastown", "gt-b")
	if gastownB.UpdateCount != 1 || gastownB.DistinctActorCount != 1 {
		t.Errorf("gt-b updates = %d, actors = %d, want 1 and 1", gastownB.UpdateCount, gastownB.DistinctActorCount)
	}
	if gastownB.ClaimedAt != "" || gastownB.ClosedAt != "" || gastownB.ReopenedCount != 0 {
		t.Errorf("gt-b carries stamps it has no event for: %+v", gastownB)
	}

	townA := findBeadChange(t, rows, "town", "gt-a")
	if townA.UpdateCount != 1 || townA.LabelAddedCount != 1 || townA.DistinctActorCount != 1 {
		t.Errorf("town/gt-a updates = %d, labels = %d, actors = %d, want 1, 1 and 1",
			townA.UpdateCount, townA.LabelAddedCount, townA.DistinctActorCount)
	}
	if townA.ClosedAt != "" {
		t.Errorf("town/gt-a closed_at = %q, want empty: the databases are counted apart", townA.ClosedAt)
	}
}

func TestBeadChangesTextUpdatesAndFirstFiledDescription(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-text", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
			archiveRow("gt-text", "updated", "alice", `{"description":"filed","created_at":"2026-10-01T00:00:00Z"}`, `{"description":"revised"}`, "2026-10-01T00:01:00Z"),
			archiveRow("gt-text", "updated", "bob", `{"description":"revised"}`, `{"assignee":"bob"}`, "2026-10-01T00:02:00Z"),
			archiveRow("gt-text", "updated", "bob", `{"description":"revised","notes":"n"}`, `{"notes":"more"}`, "2026-10-01T00:05:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if dropped.Count() != 0 {
		t.Fatalf("dropped %d rows, want none: %+v", dropped.Count(), dropped.Items)
	}
	row := findBeadChange(t, rows, "gastown", "gt-text")
	if row.UpdateCount != 3 {
		t.Errorf("updates = %d, want 3: the assignee-only row is an update", row.UpdateCount)
	}
	if row.TextUpdateCount != 2 {
		t.Errorf("text updates = %d, want 2: description and notes rows only", row.TextUpdateCount)
	}
	if row.FirstFiledDescription != "filed" {
		t.Errorf("first_filed_description = %q, want the description from the earliest description update's old_value", row.FirstFiledDescription)
	}
	if row.SecondsFromCreatedToFirstTextUpdate == nil || *row.SecondsFromCreatedToFirstTextUpdate != 60 {
		t.Errorf("seconds from created to first text update = %v, want 60", row.SecondsFromCreatedToFirstTextUpdate)
	}
}

func TestBeadChangesDropsUnparseableRowsLoudly(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
			archiveRow("gt-1", "updated", "alice", `{"description":"d"}`, `{"assignee":"bob"}`, "not-a-time"),
			archiveRow("gt-1", "updated", "alice", `{"description":"d"}`, `{"assignee":`, "2026-10-01T00:02:00Z"),
			archiveRow("gt-1", "updated", "alice", `{"description":"d"}`, `{"priority":1}`, "2026-10-01T00:03:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1: %+v", len(rows), rows)
	}
	if rows[0].UpdateCount != 1 {
		t.Errorf("updates = %d, want 1: the readable update still counts", rows[0].UpdateCount)
	}
	if dropped.Count() != 2 {
		t.Fatalf("dropped %d items, want 2: %+v", dropped.Count(), dropped.Items)
	}
	var reasons []string
	for _, item := range dropped.Items {
		reasons = append(reasons, item.Reason)
		if !strings.Contains(item.Source, "events-gastown.csv.gz") {
			t.Errorf("drop source = %q, want the file it was read from", item.Source)
		}
	}
	joined := strings.Join(reasons, "\n")
	if !strings.Contains(joined, "created_at") {
		t.Errorf("drop reasons %q do not name the bad created_at", reasons)
	}
	if !strings.Contains(joined, "new_value") {
		t.Errorf("drop reasons %q do not name the bad new_value", reasons)
	}
}

func TestWriteBeadChangesCSVIsStable(t *testing.T) {
	t.Parallel()
	seconds := 60
	rows := []BeadChangeRow{
		{
			Database: "gastown", IssueID: "gt-b", CreatedAt: "2026-10-02T00:00:00Z",
			UpdateCount: 1, DistinctActorCount: 1,
		},
		{
			Database: "gastown", IssueID: "gt-a", CreatedAt: "2026-10-01T00:00:00Z",
			FirstUpdateAt: "2026-10-01T00:01:00Z", ClaimedAt: "2026-10-01T00:02:00Z",
			UpdateCount: 2, TextUpdateCount: 1, LabelAddedCount: 1,
			DistinctActorCount: 2, SecondsFromCreatedToFirstTextUpdate: &seconds,
			FirstFiledDescription: `one, "two"` + "\nthree",
		},
	}
	var first, second bytes.Buffer
	if err := WriteBeadChangesCSV(&first, rows, nil); err != nil {
		t.Fatalf("first write: %v", err)
	}
	reversed := []BeadChangeRow{rows[1], rows[0]}
	if err := WriteBeadChangesCSV(&second, reversed, nil); err != nil {
		t.Fatalf("second write: %v", err)
	}
	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatalf("writes differ by input order:\n%q\n%q", first.String(), second.String())
	}

	records, err := csv.NewReader(bytes.NewReader(first.Bytes())).ReadAll()
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("got %d records, want a header and two rows", len(records))
	}
	if !reflect.DeepEqual(records[0], BeadChangeColumns) {
		t.Errorf("header = %v, want %v", records[0], BeadChangeColumns)
	}
	if records[1][1] != "gt-a" {
		t.Errorf("first row is %q, want gt-a: rows sort by database then issue id", records[1][1])
	}
	if got := records[1][len(BeadChangeColumns)-1]; got != "60" {
		t.Errorf("seconds_from_created_to_first_text_update cell = %q, want 60: the last column", got)
	}
	for _, record := range records {
		for _, cell := range record {
			if strings.Contains(cell, "three") {
				t.Errorf("a written cell holds the description text: %q", cell)
			}
		}
	}
}

// failsAfterWriter accepts allow writes and fails every one after them, so a test
// drives the CSV writer's failure paths.
type failsAfterWriter struct {
	allow int
	wrote int
}

func (w *failsAfterWriter) Write(p []byte) (int, error) {
	if w.wrote >= w.allow {
		return 0, errors.New("write failed")
	}
	w.wrote++
	return len(p), nil
}

func TestWriteBeadChangesCSVReportsWriteFailures(t *testing.T) {
	t.Parallel()
	rows := []BeadChangeRow{{Database: "gastown", IssueID: "gt-a"}}
	cases := []struct {
		name  string
		allow int
		want  string
	}{
		// The header is the first write; the first row is the second.
		{name: "header write fails", allow: 0, want: "header"},
		{name: "row write fails", allow: 1, want: "row 2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := WriteBeadChangesCSV(&failsAfterWriter{allow: tc.allow}, rows, nil)
			if err == nil {
				t.Fatalf("no error from a writer that fails after %d writes, want one", tc.allow)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to name %q", err, tc.want)
			}
		})
	}
}

func TestBeadChangesTakesLatestCloseAndEarliestClaim(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
			archiveRow("gt-1", "claimed", "alice", "", "", "2026-10-01T00:10:00Z"),
			archiveRow("gt-1", "claimed", "bob", "", "", "2026-10-01T00:20:00Z"),
			archiveRow("gt-1", "closed", "bob", "", "", "2026-10-01T01:00:00Z"),
			archiveRow("gt-1", "reopened", "bob", "", "", "2026-10-01T02:00:00Z"),
			archiveRow("gt-1", "closed", "bob", "", "", "2026-10-01T03:00:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	row := findBeadChange(t, rows, "gastown", "gt-1")
	if row.ClaimedAt != "2026-10-01T00:10:00Z" {
		t.Errorf("claimed_at = %q, want the first claimed event", row.ClaimedAt)
	}
	if row.ClosedAt != "2026-10-01T03:00:00Z" {
		t.Errorf("closed_at = %q, want the last close", row.ClosedAt)
	}
}

func TestBeadChangesFallsBackToOldValueCreatedAt(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-old", "updated", "alice", `{"created_at":"2026-09-01T00:00:00Z","description":"d"}`, `{"description":"revised"}`, "2026-10-01T00:03:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	row := findBeadChange(t, rows, "gastown", "gt-old")
	if row.CreatedAt != "2026-09-01T00:00:00Z" {
		t.Errorf("created_at = %q, want the created_at from the earliest update's old_value", row.CreatedAt)
	}
	if row.SecondsFromCreatedToFirstTextUpdate == nil || *row.SecondsFromCreatedToFirstTextUpdate != 2592180 {
		t.Errorf("seconds from created to first text update = %v, want 2592180", row.SecondsFromCreatedToFirstTextUpdate)
	}
}

func TestBeadChangesAcceptsDoltDatetime(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01 00:00:00"),
			archiveRow("gt-1", "updated", "alice", `{"description":"d"}`, `{"description":"revised"}`, "2026-10-01 00:02:00"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if dropped.Count() != 0 {
		t.Fatalf("dropped %d rows of a Dolt DATETIME export: %+v", dropped.Count(), dropped.Items)
	}
	row := findBeadChange(t, rows, "gastown", "gt-1")
	if row.CreatedAt != "2026-10-01 00:00:00" {
		t.Errorf("created_at = %q, want the export's own text", row.CreatedAt)
	}
	if row.SecondsFromCreatedToFirstTextUpdate == nil || *row.SecondsFromCreatedToFirstTextUpdate != 120 {
		t.Errorf("seconds from created to first text update = %v, want 120", row.SecondsFromCreatedToFirstTextUpdate)
	}
}

func TestBeadChangesRefusesBadRows(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		row  []string
		want string
	}{
		{
			name: "empty issue id",
			row:  archiveRow("", "created", "alice", "", `{}`, "2026-10-01T00:00:00Z"),
			want: "issue_id",
		},
		{
			name: "unknown event type",
			row:  archiveRow("gt-1", "deleted", "alice", "", "", "2026-10-01T00:00:00Z"),
			want: "event_type",
		},
		{
			name: "bad created_at",
			row:  archiveRow("gt-1", "created", "alice", "", `{}`, "yesterday"),
			want: "created_at",
		},
		{
			name: "new_value is array",
			row:  archiveRow("gt-1", "updated", "alice", `{}`, `["x"]`, "2026-10-01T00:00:00Z"),
			want: "new_value",
		},
		{
			name: "new_value is null",
			row:  archiveRow("gt-1", "updated", "alice", `{}`, `null`, "2026-10-01T00:00:00Z"),
			want: "new_value",
		},
		{
			name: "old_value is not an object",
			row:  archiveRow("gt-1", "updated", "alice", `"d"`, `{"assignee":"bob"}`, "2026-10-01T00:00:00Z"),
			want: "old_value",
		},
		{
			name: "old_value description is not a string",
			row:  archiveRow("gt-1", "updated", "alice", `{"description":7}`, `{"assignee":"bob"}`, "2026-10-01T00:00:00Z"),
			want: "old_value.description",
		},
		{
			name: "old_value created_at is not a string",
			row:  archiveRow("gt-1", "updated", "alice", `{"created_at":7}`, `{"assignee":"bob"}`, "2026-10-01T00:00:00Z"),
			want: "old_value.created_at",
		},
		{
			name: "old_value created_at is not a timestamp",
			row:  archiveRow("gt-1", "updated", "alice", `{"created_at":"yesterday"}`, `{"assignee":"bob"}`, "2026-10-01T00:00:00Z"),
			want: "old_value.created_at",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fsys := eventsFS("archive", map[string][]byte{
				"events-gastown.csv.gz": eventsArchive(t, [][]string{
					archiveRow("gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
					tc.row,
					archiveRow("gt-2", "created", "alice", "", `{"title":"u"}`, "2026-10-01T00:01:00Z"),
				}),
			})
			var dropped Dropped
			rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if len(rows) != 2 || dropped.Count() != 1 {
				t.Fatalf("got %d rows and %d drops, want 2 rows and 1 drop: %+v", len(rows), dropped.Count(), dropped.Items)
			}
			if !strings.Contains(dropped.Items[0].Reason, tc.want) {
				t.Errorf("drop reason = %q, want it to name %q", dropped.Items[0].Reason, tc.want)
			}
		})
	}
}

func TestBeadChangesFailsUnreadableFiles(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
		}),
		"events-broken.csv.gz": []byte("not gzip"),
		"events-.csv.gz":       eventsArchive(t, nil),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	// A partial load is not a clean one: the good rows come back beside an error
	// naming the files that were not read.
	if err == nil {
		t.Fatalf("partial load returned no error, want one naming the unreadable files")
	}
	for _, want := range []string{"events-.csv.gz", "events-broken.csv.gz"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("load error = %q, want it to name %q", err, want)
		}
	}
	if len(rows) != 1 || rows[0].Database != "gastown" {
		t.Fatalf("rows = %+v, want only gastown's: one unreadable file does not stop the others", rows)
	}
	wantFailed := []string{"archive:archive/events-.csv.gz", "archive:archive/events-broken.csv.gz"}
	if !reflect.DeepEqual(dropped.Failed, wantFailed) {
		t.Errorf("failed = %v, want %v", dropped.Failed, wantFailed)
	}
}

func TestBeadChangesFailsFileMissingColumn(t *testing.T) {
	t.Parallel()
	withoutActor := []string{"issue_id", "event_type", "old_value", "new_value", "comment", "created_at", "id"}
	fsys := eventsFS("archive", map[string][]byte{
		"events-noactor.csv.gz": eventsArchiveWithHeader(t, withoutActor, [][]string{
			{"gt-1", "created", "", `{"title":"t"}`, "", "2026-10-01T00:00:00Z", ""},
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err == nil || !strings.Contains(err.Error(), "events-noactor.csv.gz") {
		t.Fatalf("load error = %v, want one naming the file whose header lacks a column", err)
	}
	if len(rows) != 0 {
		t.Fatalf("rows = %+v, want none: the file names no actor column", rows)
	}
	if len(dropped.Failed) != 1 || dropped.Failed[0] != "archive:archive/events-noactor.csv.gz" {
		t.Fatalf("failed = %v, want the file whose header lacks actor", dropped.Failed)
	}
	if !strings.Contains(dropped.Items[0].Reason, "actor") {
		t.Errorf("reason = %q, want it to name the missing column", dropped.Items[0].Reason)
	}
}

func TestBeadChangesStopsAtATruncatedFile(t *testing.T) {
	t.Parallel()
	whole := eventsArchive(t, [][]string{
		archiveRow("gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
	})
	truncated := whole[:len(whole)-8] // drop the gzip trailer
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown.csv.gz": truncated,
		"events-town.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-2", "created", "bob", "", `{"title":"u"}`, "2026-10-01T00:00:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	// The rows before the truncation are complete records and still load; the
	// file itself is failed, and the error says the load is partial.
	if err == nil || !strings.Contains(err.Error(), "events-gastown.csv.gz") {
		t.Fatalf("load error = %v, want one naming the truncated file", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want both databases' records before the truncation", rows)
	}
	want := "archive:archive/events-gastown.csv.gz"
	if !reflect.DeepEqual(dropped.Failed, []string{want}) {
		t.Fatalf("failed = %v, want %q: a truncated file is recorded", dropped.Failed, want)
	}
}

func TestBeadChangesDropsAWrongWidthRowAndKeepsReading(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
			{"gt-1", "updated", "alice"},
			archiveRow("gt-1", "updated", "alice", `{"description":"d"}`, `{"priority":1}`, "2026-10-01T00:01:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(rows) != 1 || rows[0].UpdateCount != 1 {
		t.Fatalf("rows = %+v, want the row after the short one to load", rows)
	}
	if dropped.Count() != 1 || len(dropped.Failed) != 0 {
		t.Fatalf("dropped %d items and %d failed files, want one bad row and no failed file", dropped.Count(), len(dropped.Failed))
	}
}

func TestBeadChangesRefusesUnlistableDirectory(t *testing.T) {
	t.Parallel()
	var dropped Dropped
	if _, err := LoadBeadChangesArchive(fstest.MapFS{}, "archive", &dropped); err == nil {
		t.Fatal("listing a missing archive directory returned no error, want an error")
	}
}

func TestBeadChangesRefusesNilFilesystem(t *testing.T) {
	t.Parallel()
	if _, err := LoadBeadChangesArchive(nil, "archive", nil); err == nil {
		t.Fatal("a nil filesystem returned no error, want an error")
	}
}

// A malformed record is a *csv.ParseError, not a read error: encoding/csv is
// still usable after it, so the row is dropped and the rows after it load.
func TestBeadChangesDropsAMalformedRecordAndKeepsReading(t *testing.T) {
	t.Parallel()
	var text bytes.Buffer
	w := csv.NewWriter(&text)
	for _, rec := range [][]string{
		eventsArchiveHeader,
		archiveRow("gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
		archiveRow("gt-1", "updated", "alice", `{"description":"d"}`, `{"priority":1}`, "2026-10-01T00:01:00Z"),
		archiveRow("gt-1", "updated", "alice", `{"description":"d"}`, `{"priority":1}`, "2026-10-01T00:02:00Z"),
	} {
		if err := w.Write(rec); err != nil {
			t.Fatalf("write record: %v", err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		t.Fatalf("flush records: %v", err)
	}
	// The record on line 3 loses a doubled quote, so its new_value ends a quoted
	// field with a bare quote; encoding/csv refuses it and reads line 4 next.
	corrupt, uncorrupted := `"{""priority"":1}"`, `"{"priority":1}"`
	raw := strings.Replace(text.String(), corrupt, uncorrupted, 1)
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown.csv.gz": gzipText(t, raw),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v; a malformed record is not a file failure", err)
	}
	if len(rows) != 1 || rows[0].UpdateCount != 1 {
		t.Fatalf("rows = %+v, want the row after the malformed record to load", rows)
	}
	if dropped.Count() != 1 || len(dropped.Failed) != 0 {
		t.Fatalf("dropped %d items and %d failed files, want one bad row and no failed file", dropped.Count(), len(dropped.Failed))
	}
	if reason := dropped.Items[0].Reason; !strings.Contains(reason, "row 3") {
		t.Errorf("drop reason = %q, want the malformed record's row number", reason)
	}
}

// The fallback creation stamp is the earliest old_value.created_at, not the
// first one the file lists: an archive's rows need not be in event order.
func TestBeadChangesFallsBackToTheEarliestOldValueCreatedAt(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-old", "updated", "alice", `{"created_at":"2026-09-05T00:00:00Z","description":"d"}`, `{"assignee":"bob"}`, "2026-10-01T00:01:00Z"),
			archiveRow("gt-old", "updated", "alice", `{"created_at":"2026-09-01T00:00:00Z","description":"d"}`, `{"description":"revised"}`, "2026-10-01T00:02:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	row := findBeadChange(t, rows, "gastown", "gt-old")
	if row.CreatedAt != "2026-09-01T00:00:00Z" {
		t.Errorf("created_at = %q, want the earliest old_value.created_at", row.CreatedAt)
	}
	// 2026-09-01T00:00:00Z to the text update at 2026-10-01T00:02:00Z.
	if row.SecondsFromCreatedToFirstTextUpdate == nil || *row.SecondsFromCreatedToFirstTextUpdate != 2592120 {
		t.Errorf("seconds from created to first text update = %v, want 2592120 from the earliest stamp", row.SecondsFromCreatedToFirstTextUpdate)
	}
}

// Every stamp is the earliest or latest event of its kind, whatever order the
// file lists the rows in.
func TestBeadChangesReadsStampsOutOfOrder(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-1", "closed", "bob", "", "", "2026-10-01T03:00:00Z"),
			archiveRow("gt-1", "updated", "bob", `{"description":"revised"}`, `{"assignee":"bob"}`, "2026-10-01T00:05:00Z"),
			archiveRow("gt-1", "claimed", "bob", "", "", "2026-10-01T00:20:00Z"),
			archiveRow("gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T04:00:00Z"),
			archiveRow("gt-1", "updated", "alice", `{"description":"filed"}`, `{"description":"revised"}`, "2026-10-01T00:01:00Z"),
			archiveRow("gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
			archiveRow("gt-1", "claimed", "alice", "", "", "2026-10-01T00:10:00Z"),
			archiveRow("gt-1", "closed", "bob", "", "", "2026-10-01T01:00:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	row := findBeadChange(t, rows, "gastown", "gt-1")
	for _, cell := range []struct{ name, got, want string }{
		{"created_at", row.CreatedAt, "2026-10-01T00:00:00Z"},
		{"first_update_at", row.FirstUpdateAt, "2026-10-01T00:01:00Z"},
		{"claimed_at", row.ClaimedAt, "2026-10-01T00:10:00Z"},
		{"closed_at", row.ClosedAt, "2026-10-01T03:00:00Z"},
		{"first_filed_description", row.FirstFiledDescription, "filed"},
	} {
		if cell.got != cell.want {
			t.Errorf("%s = %q, want %q whatever the row order", cell.name, cell.got, cell.want)
		}
	}
	if row.SecondsFromCreatedToFirstTextUpdate == nil || *row.SecondsFromCreatedToFirstTextUpdate != 60 {
		t.Errorf("seconds from created to first text update = %v, want 60 from the earliest update", row.SecondsFromCreatedToFirstTextUpdate)
	}
}

// The archive lives in a date-named directory inside .runtime: the loader reads
// the database exports under that path and ignores the other files a real
// export directory holds.
func TestBeadChangesReadsTheProductionArchiveDirectory(t *testing.T) {
	t.Parallel()
	const dir = ".runtime/archive/events-20261102"
	fsys := fstest.MapFS{
		dir + "/events-gastown.csv.gz": {Data: eventsArchive(t, [][]string{
			archiveRow("gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
		})},
		dir + "/events-town.csv.gz": {Data: eventsArchive(t, [][]string{
			archiveRow("gt-1", "created", "frank", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
		})},
		// Not a database export: a note, a file of another suffix, and a
		// subdirectory that holds a name the loader would otherwise read.
		dir + "/README.txt":              {Data: []byte("export notes")},
		dir + "/events-20261102.csv":     {Data: []byte("not gzip")},
		dir + "/partial/events-x.csv.gz": {Data: []byte("not gzip")},
	}
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, dir, &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if dropped.Count() != 0 {
		t.Fatalf("dropped %d items from a healthy export directory: %+v", dropped.Count(), dropped.Items)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want gastown's and town's", rows)
	}
	findBeadChange(t, rows, "gastown", "gt-1")
	findBeadChange(t, rows, "town", "gt-1")
}

// A caller may share one Dropped between loaders: a source another loader
// failed is not this load's gap.
func TestBeadChangesDoesNotFailOnAnotherLoadersFailure(t *testing.T) {
	t.Parallel()
	dropped := Dropped{}
	dropped.Fail("bd:/g", "bd list failed")
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
		}),
	})
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v; another loader's failed source is not this load's", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want the healthy file's row", rows)
	}
}

// archiveRowWithID is archiveRow with the events row's id set, so a test can
// place the same event in two files.
func archiveRowWithID(id, issue, kind, actor, oldValue, newValue, createdAt string) []string {
	return []string{issue, kind, actor, oldValue, newValue, "", createdAt, id}
}

// The daemon's day file for a database is events-<db>-<date>.csv.gz, and the
// export's lookback window re-reads the rows before it. An event in both files
// is counted once, and the copy is logged.
func TestBeadChangesCountsAnEventOnceAcrossDatedFiles(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown-20261101.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("7", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
			archiveRowWithID("8", "gt-1", "label_added", "alice", "", "", "2026-10-02T00:00:00Z"),
		}),
		"events-gastown-20261102.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("8", "gt-1", "label_added", "alice", "", "", "2026-10-02T00:00:00Z"),
			archiveRowWithID("9", "gt-1", "closed", "alice", "", "", "2026-10-03T00:00:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	row := findBeadChange(t, rows, "gastown", "gt-1")
	if row.LabelAddedCount != 1 {
		t.Errorf("LabelAddedCount = %d, want 1: event 8 is in both files", row.LabelAddedCount)
	}
	if row.UpdateCount != 0 || row.ClosedAt != "2026-10-03T00:00:00Z" {
		t.Errorf("row = %+v, want the closed event counted and no updates", row)
	}
	if dropped.Count() != 1 {
		t.Fatalf("dropped = %+v, want the one repeated event logged", dropped.Items)
	}
	if got := dropped.Items[0]; got.Source != "archive:archive/events-gastown-20261102.csv.gz" || !strings.Contains(got.Reason, "event id 8") {
		t.Errorf("drop = %+v, want event 8 logged against the later file", got)
	}
}

// The ids a repeat is matched against are kept for the window the archive
// re-reads, not for the whole archive: a repeat older than the newest row by
// more than the window is outside anything the writer produces, and is counted
// as the new event it looks like.
func TestBeadChangesCountsARepeatBeyondTheWindowAgain(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown-20261101.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("7", "gt-1", "label_added", "alice", "", "", "2026-10-01T00:00:00Z"),
			archiveRowWithID("8", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-05T00:00:00Z"),
		}),
		"events-gastown-20261103.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("7", "gt-1", "label_added", "alice", "", "", "2026-10-01T00:00:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	row := findBeadChange(t, rows, "gastown", "gt-1")
	if row.LabelAddedCount != 2 {
		t.Errorf("LabelAddedCount = %d, want 2: the repeat is older than the window the loader keeps ids for", row.LabelAddedCount)
	}
	if dropped.Count() != 0 {
		t.Errorf("dropped = %+v, want none: an id outside the window is not seen as a repeat", dropped.Items)
	}
}

// The window is measured from the rows counted before the file, not from the
// rows inside it: a run that missed days re-reads an old event and writes much
// newer rows into the same file, and the old event is still counted once.
func TestBeadChangesKeepsABackdatedRepeatInTheNextFile(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown-20261002.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("1", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
			archiveRowWithID("2", "gt-1", "label_added", "alice", "", "", "2026-10-02T00:00:00Z"),
		}),
		"events-gastown-20261025.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("9", "gt-1", "closed", "alice", "", "", "2026-10-25T00:00:00Z"),
			archiveRowWithID("2", "gt-1", "label_added", "alice", "", "", "2026-10-02T00:00:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	row := findBeadChange(t, rows, "gastown", "gt-1")
	if row.LabelAddedCount != 1 {
		t.Errorf("LabelAddedCount = %d, want 1: the newer row beside the repeat does not move the window before the file", row.LabelAddedCount)
	}
	if dropped.Count() != 1 {
		t.Fatalf("dropped = %+v, want the one repeat logged", dropped.Items)
	}
	if got := dropped.Items[0]; got.Source != "archive:archive/events-gastown-20261025.csv.gz" {
		t.Errorf("drop = %+v, want it logged against the later file", got)
	}
}

// A repeat is expected where the lookback overlaps, so the load reports every
// repeat as one Dropped line naming the first, not one line per row: a full
// re-import would otherwise fill the log with the archive it repeated.
func TestBeadChangesLogsRepeatsAsOneDrop(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown-20261101.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("1", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
			archiveRowWithID("2", "gt-1", "label_added", "alice", "", "", "2026-10-01T01:00:00Z"),
			archiveRowWithID("3", "gt-1", "closed", "alice", "", "", "2026-10-01T02:00:00Z"),
		}),
		"events-gastown-20261102.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("1", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
			archiveRowWithID("2", "gt-1", "label_added", "alice", "", "", "2026-10-01T01:00:00Z"),
			archiveRowWithID("3", "gt-1", "closed", "alice", "", "", "2026-10-01T02:00:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	row := findBeadChange(t, rows, "gastown", "gt-1")
	if row.CreatedAt != "2026-10-01T00:00:00Z" || row.LabelAddedCount != 1 || row.ClosedAt != "2026-10-01T02:00:00Z" {
		t.Errorf("row = %+v, want each of the three events counted once", row)
	}
	if dropped.Count() != 1 {
		t.Fatalf("dropped = %+v, want one line for the three repeats", dropped.Items)
	}
	got := dropped.Items[0]
	if got.Source != "archive:archive/events-gastown-20261102.csv.gz" || !strings.Contains(got.Reason, "event id 1") {
		t.Errorf("drop = %+v, want the first repeat named against the later file", got)
	}
	if !strings.Contains(got.Reason, "3 rows in all") {
		t.Errorf("drop reason = %q, want it to count the three repeats", got.Reason)
	}
}

// A file whose database part is empty or starts or ends with a dash cannot be
// told apart from the separator around it, so the loader refuses the name
// rather than publish rows under a database nobody has.
func TestBeadChangesRefusesADashOnlyDatabaseName(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events--.csv.gz":         eventsArchive(t, nil),
		"events--20261102.csv.gz": eventsArchive(t, nil),
		"events-town-.csv.gz":     eventsArchive(t, nil),
		"events-gastown.csv.gz": eventsArchive(t, [][]string{
			archiveRow("gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err == nil {
		t.Fatalf("load returned no error, want one naming the files whose database part is a dash")
	}
	for _, want := range []string{"events--.csv.gz", "events--20261102.csv.gz", "events-town-.csv.gz"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("load error = %q, want it to name %q", err, want)
		}
	}
	if len(rows) != 1 || rows[0].Database != "gastown" {
		t.Fatalf("rows = %+v, want only gastown's", rows)
	}
	wantFailed := []string{
		"archive:archive/events--.csv.gz",
		"archive:archive/events--20261102.csv.gz",
		"archive:archive/events-town-.csv.gz",
	}
	if !reflect.DeepEqual(dropped.Failed, wantFailed) {
		t.Errorf("failed = %v, want %v", dropped.Failed, wantFailed)
	}
}

// A dated file's database is the name before its eight-digit date; a name whose
// last part is not a date is the whole database. events-hq-20261103.csv.gz is
// hq's, not a database called hq-20261103.
func TestLoadBeadChangesArchiveReadsDatedNames(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-hq-20261103.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("1", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
		}),
		"events-my-db-20261102.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("1", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
		}),
		"events-bar-2026110.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("1", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if dropped.Count() != 0 {
		t.Fatalf("dropped = %+v, want none: the databases differ, so the ids do not repeat", dropped.Items)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %+v, want one per database", rows)
	}
	findBeadChange(t, rows, "hq", "gt-1")
	findBeadChange(t, rows, "my-db", "gt-1")
	findBeadChange(t, rows, "bar-2026110", "gt-1")
}

// The id is the key that matches a row across files, so a file whose header
// lacks it is unreadable and fails rather than counting every copy.
func TestBeadChangesFailsAFileWithoutAnIDColumn(t *testing.T) {
	t.Parallel()
	withoutID := []string{"issue_id", "event_type", "actor", "old_value", "new_value", "comment", "created_at"}
	fsys := eventsFS("archive", map[string][]byte{
		"events-gastown-20261102.csv.gz": eventsArchiveWithHeader(t, withoutID, [][]string{
			{"gt-1", "created", "alice", "", `{"title":"t"}`, "", "2026-10-01T00:00:00Z"},
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err == nil || !strings.Contains(err.Error(), "events-gastown-20261102.csv.gz") {
		t.Fatalf("load error = %v, want one naming the file whose header lacks id", err)
	}
	if len(rows) != 0 {
		t.Fatalf("rows = %+v, want none from a file without ids", rows)
	}
	if len(dropped.Items) == 0 || !strings.Contains(dropped.Items[0].Reason, "columns: id") {
		t.Errorf("drops = %+v, want the reason to name the missing id column", dropped.Items)
	}
}

// A database's day files are one history, not one per day: two dated files for
// one database roll up to one row per issue id.
func TestLoadBeadChangesArchiveMergesDays(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-hq-20261102.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("1", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-11-01T00:00:00Z"),
		}),
		"events-hq-20261103.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("2", "gt-1", "label_added", "alice", "", "bug", "2026-11-02T00:00:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one history for hq/gt-1 across both days", rows)
	}
	row := findBeadChange(t, rows, "hq", "gt-1")
	if row.CreatedAt != "2026-11-01T00:00:00Z" || row.LabelAddedCount != 1 {
		t.Errorf("row = %+v, want both days' events folded into one history", row)
	}
}

// The one-off export and the daemon's dated files hold the same events, so a
// row is counted once by its id however many files carry it: the rows are the
// same as the export's alone, and the repeat is reported.
func TestLoadBeadChangesArchiveDedupesByEventID(t *testing.T) {
	t.Parallel()
	events := [][]string{
		archiveRowWithID("1", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
		archiveRowWithID("2", "gt-1", "label_added", "alice", "", "bug", "2026-10-02T00:00:00Z"),
	}
	alone := eventsFS("archive", map[string][]byte{
		"events-hq.csv.gz": eventsArchive(t, events),
	})
	both := eventsFS("archive", map[string][]byte{
		"events-hq.csv.gz":          eventsArchive(t, events),
		"events-hq-20261103.csv.gz": eventsArchive(t, events),
	})
	var aloneDropped, bothDropped Dropped
	aloneRows, err := LoadBeadChangesArchive(alone, "archive", &aloneDropped)
	if err != nil {
		t.Fatalf("load export alone: %v", err)
	}
	bothRows, err := LoadBeadChangesArchive(both, "archive", &bothDropped)
	if err != nil {
		t.Fatalf("load export and day file: %v", err)
	}
	if !reflect.DeepEqual(bothRows, aloneRows) {
		t.Errorf("rows with both files = %+v, want the export's alone %+v", bothRows, aloneRows)
	}
	row := findBeadChange(t, bothRows, "hq", "gt-1")
	if row.LabelAddedCount != 1 {
		t.Errorf("LabelAddedCount = %d, want 1: the event is in both files", row.LabelAddedCount)
	}
	if aloneDropped.Count() != 0 {
		t.Errorf("dropped loading the export alone = %+v, want none", aloneDropped.Items)
	}
	if got := bothDropped.Count(); got != 1 {
		t.Errorf("dropped = %+v, want one line for the repeated events", bothDropped.Items)
	}
}

// A dolt-log file is the archive's commit log, not an events export: it is not
// read, and it is not a gap in the events either.
func TestLoadBeadChangesArchiveIgnoresDoltLogFiles(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"dolt-log-hq-20261103.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("1", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("rows = %+v, want none: a dolt-log file is not an events export", rows)
	}
	if dropped.Count() != 0 || len(dropped.Failed) != 0 {
		t.Fatalf("dropped = %+v, failed = %v; want an ignored file to be no gap", dropped.Items, dropped.Failed)
	}
}

// An event's id is its key across files. A row without one can never be matched
// against a repeat, so it is refused and named with its file and row number,
// like any other row outside the archive's shape.
func TestLoadBeadChangesArchiveRefusesEmptyEventID(t *testing.T) {
	t.Parallel()
	fsys := eventsFS("archive", map[string][]byte{
		"events-hq-20261103.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("1", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
			{"gt-1", "label_added", "alice", "", "bug", "", "2026-10-02T00:00:00Z", ""},
		}),
	})
	var dropped Dropped
	rows, err := LoadBeadChangesArchive(fsys, "archive", &dropped)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(rows) != 1 || rows[0].LabelAddedCount != 0 {
		t.Fatalf("rows = %+v, want only the row that has an id", rows)
	}
	if dropped.Count() != 1 {
		t.Fatalf("dropped = %+v, want the id-less row refused", dropped.Items)
	}
	got := dropped.Items[0]
	if got.Source != "archive:archive/events-hq-20261103.csv.gz" {
		t.Errorf("drop source = %q, want the file that carries the row", got.Source)
	}
	if !strings.Contains(got.Reason, "row 3") || !strings.Contains(got.Reason, "empty id") {
		t.Errorf("drop reason = %q, want the row number and the empty id", got.Reason)
	}
}

// The metrics extract names the bead-change archive through one function, and
// that function reads the daemon's own archive_dir: the town's dolt-archive
// runtime directory. An unset setting means the archive is off, and a config
// that cannot be read is an error, never a directory nobody named.
func TestMetricsArchiveDirIsTheDaemonArchive(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		body    func(town string) string
		want    func(town string) string
		wantErr bool
	}{
		{
			name: "the daemon archive",
			body: func(town string) string {
				return `{"type":"daemon-patrol-config","version":1,"patrols":{"scheduled_maintenance":{"archive_dir":"` +
					filepath.Join(town, ".runtime", "dolt-archive") + `"}}}`
			},
			want: func(town string) string { return filepath.Join(town, ".runtime", "dolt-archive") },
		},
		{
			name: "unset is off",
			body: func(string) string {
				return `{"type":"daemon-patrol-config","version":1,"patrols":{"scheduled_maintenance":{}}}`
			},
			want: func(string) string { return "" },
		},
		{
			name:    "unreadable config",
			body:    func(string) string { return `{` },
			want:    func(string) string { return "" },
			wantErr: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			path := filepath.Join(town, "mayor", "daemon.json")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.body(town)), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := MetricsArchiveDir(town)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("MetricsArchiveDir = %q, nil; want an error for an unreadable config", got)
				}
				return
			}
			if err != nil || got != tc.want(town) {
				t.Fatalf("MetricsArchiveDir = %q, %v; want %q", got, err, tc.want(town))
			}
		})
	}
}

// A partial archive would publish as a complete dataset, so the writer refuses
// it and writes nothing.
func TestWriteBeadChangesCSVRefusesAPartialArchive(t *testing.T) {
	t.Parallel()
	dropped := Dropped{}
	dropped.Fail("archive:archive/events-town.csv.gz", "not gzip")
	var buf bytes.Buffer
	err := WriteBeadChangesCSV(&buf, []BeadChangeRow{{Database: "gastown", IssueID: "gt-a"}}, &dropped)
	if err == nil {
		t.Fatal("a dropped file wrote a dataset, want a refusal")
	}
	if !strings.Contains(err.Error(), "events-town.csv.gz") {
		t.Errorf("error = %q, want it to name the unreadable file", err)
	}
	if buf.Len() != 0 {
		t.Errorf("wrote %q, want nothing from a partial archive", buf.String())
	}
}
