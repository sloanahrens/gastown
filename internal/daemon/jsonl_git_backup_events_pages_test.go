package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

// eventsPageCall is one call of the paged read's readPage seam.
type eventsPageCall struct {
	afterCreatedAt string
	afterID        string
	limit          int
}

// eventsPagedRows is a fake events table read in pages: lines are in
// created_at, id order, each call returns the rows after its keyset, and a
// stuck fake returns the first page whatever keyset it is given. err fails
// every call; errAt fails the call at that 1-based position and serves the
// calls before it.
type eventsPagedRows struct {
	lines []string
	calls []eventsPageCall
	err   error
	errAt int
	stuck bool
}

func (f *eventsPagedRows) readPage(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error) {
	f.calls = append(f.calls, eventsPageCall{afterCreatedAt, afterID, limit})
	if f.err != nil && (f.errAt == 0 || f.errAt == len(f.calls)) {
		return nil, f.err
	}
	start := 0
	if afterID != "" && !f.stuck {
		start = -1
		for i, line := range f.lines {
			var row struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				return nil, err
			}
			if row.ID == afterID {
				start = i + 1
				break
			}
		}
		if start < 0 {
			return nil, errors.New("no row " + afterID)
		}
	}
	end := min(start+limit, len(f.lines))
	page := make([]json.RawMessage, 0, end-start)
	for _, line := range f.lines[start:end] {
		page = append(page, json.RawMessage(line))
	}
	return page, nil
}

// eventsExportLines is every line the events export in dir holds, in file
// order.
func eventsExportLines(t *testing.T, dir string) []string {
	t.Helper()
	paths, err := jsonlShardPaths(dir, "events")
	if err != nil {
		t.Fatalf("listing the events export: %v", err)
	}
	var lines []string
	for _, path := range paths {
		got, err := readEventLines(path)
		if err != nil {
			t.Fatalf("reading %s: %v", filepath.Base(path), err)
		}
		lines = append(lines, got...)
	}
	return lines
}

// TestExportEventsPages: the paged read writes every page as it arrives, in
// order, stops on a short page, and refuses the inputs it cannot continue from
// (gt-y77tfo).
func TestExportEventsPages(t *testing.T) {
	t.Parallel()
	rows := []string{
		`{"id":"e1","created_at":"2026-10-31 10:00:00","type":"created"}`,
		`{"id":"e2","created_at":"2026-10-31 10:00:01","type":"created"}`,
		`{"id":"e3","created_at":"2026-10-31 10:00:01","type":"updated"}`,
		`{"id":"e4","created_at":"2026-10-31 10:00:02","type":"created"}`,
		`{"id":"e5","created_at":"2026-10-31 10:00:03","type":"deleted"}`,
	}
	unwanted := strings.Join(rows, "\n")

	t.Run("five rows in pages of two", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		fake := &eventsPagedRows{lines: rows}
		written, err := (&Daemon{}).exportEventsPagesWith(context.Background(), osEventsExportOps(), "gt", dir, 2, fake.readPage)
		if err != nil {
			t.Fatalf("export: %v", err)
		}
		if written != 5 {
			t.Errorf("written = %d, want 5", written)
		}
		want := []eventsPageCall{{"", "", 2}, {"2026-10-31 10:00:01", "e2", 2}, {"2026-10-31 10:00:02", "e4", 2}}
		if !slices.Equal(fake.calls, want) {
			t.Errorf("page reads = %+v, want %+v", fake.calls, want)
		}
		if got := strings.Join(eventsExportLines(t, dir), "\n"); got != unwanted {
			t.Errorf("the export holds\n%s\nwant\n%s", got, unwanted)
		}
	})

	t.Run("an older export is replaced", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeEventsShard(t, dir, "events.jsonl", `{"id":"old1","created_at":"2026-10-30 10:00:00"}`)
		writeEventsShard(t, dir, "events.2.jsonl", `{"id":"old2","created_at":"2026-10-30 10:00:01"}`)
		fake := &eventsPagedRows{lines: rows}
		if _, err := (&Daemon{}).exportEventsPagesWith(context.Background(), osEventsExportOps(), "gt", dir, 2, fake.readPage); err != nil {
			t.Fatalf("export: %v", err)
		}
		if got := strings.Join(eventsExportLines(t, dir), "\n"); got != unwanted {
			t.Errorf("the export holds\n%s\nwant\n%s", got, unwanted)
		}
	})

	t.Run("a page of no rows is refused", func(t *testing.T) {
		t.Parallel()
		fake := &eventsPagedRows{lines: rows}
		if _, err := (&Daemon{}).exportEventsPagesWith(context.Background(), osEventsExportOps(), "gt", t.TempDir(), 0, fake.readPage); err == nil {
			t.Error("a page of 0 rows was read")
		}
		if len(fake.calls) != 0 {
			t.Errorf("the read was asked for %d page(s), want none", len(fake.calls))
		}
	})

	t.Run("an export that cannot be listed", func(t *testing.T) {
		t.Parallel()
		fake := &eventsPagedRows{lines: rows}
		if _, err := (&Daemon{}).exportEventsPagesWith(context.Background(), osEventsExportOps(), "gt", filepath.Join(t.TempDir(), "missing"), 2, fake.readPage); err == nil {
			t.Error("an export that cannot be listed was written")
		}
	})

	t.Run("a page cannot be read", func(t *testing.T) {
		t.Parallel()
		fake := &eventsPagedRows{err: errors.New("the read failed")}
		written, err := (&Daemon{}).exportEventsPagesWith(context.Background(), osEventsExportOps(), "gt", t.TempDir(), 2, fake.readPage)
		if err == nil {
			t.Error("a failed page read reported success")
		}
		if written != 0 {
			t.Errorf("written = %d, want 0", written)
		}
	})

	t.Run("the last row cannot move the keyset", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		fake := &eventsPagedRows{lines: []string{`{"id":"e1"}`}}
		written, err := (&Daemon{}).exportEventsPagesWith(context.Background(), osEventsExportOps(), "gt", dir, 2, fake.readPage)
		if err == nil {
			t.Error("a page whose last row has no created_at was written")
		}
		if written != 0 {
			t.Errorf("written = %d, want 0", written)
		}
		if got := eventsExportLines(t, dir); len(got) != 0 {
			t.Errorf("the export holds %v, want no rows", got)
		}
	})

	t.Run("a page that does not move the keyset stops", func(t *testing.T) {
		t.Parallel()
		fake := &eventsPagedRows{lines: rows, stuck: true}
		written, err := (&Daemon{}).exportEventsPagesWith(context.Background(), osEventsExportOps(), "gt", t.TempDir(), 2, fake.readPage)
		if err == nil {
			t.Error("a page that repeats its keyset was read again")
		}
		if written != 2 {
			t.Errorf("written = %d, want the 2 rows of the first page", written)
		}
	})

	t.Run("the filesystem work fails", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			ops  eventsExportOps
		}{
			{"an old shard cannot be cleared", func() eventsExportOps {
				ops := osEventsExportOps()
				ops.remove = func(string) error { return errors.New("the disk is read-only") }
				return ops
			}()},
			{"the first shard cannot be created", eventsOpsWithWriteFile(errors.New("the disk is full"))},
			{"a page cannot be appended", func() eventsExportOps {
				ops := osEventsExportOps()
				writes := 0
				ops.writeFile = func(name string, data []byte, perm os.FileMode) error {
					if writes++; writes > 1 {
						return errors.New("the disk is full")
					}
					return os.WriteFile(name, data, perm)
				}
				return ops
			}()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				writeEventsShard(t, dir, "events.jsonl", `{"id":"old","created_at":"2026-10-30 10:00:00"}`)
				fake := &eventsPagedRows{lines: rows}
				if _, err := (&Daemon{}).exportEventsPagesWith(context.Background(), tc.ops, "gt", dir, 2, fake.readPage); err == nil {
					t.Error("the export reported success")
				}
			})
		}
	})
}

// TestExportEventsPagesReadError: a page read that fails after a page was
// written returns the error with the rows already written, reads no further
// page, and leaves the in-progress state of the rows written (gt-t4eldj).
func TestExportEventsPagesReadError(t *testing.T) {
	t.Parallel()
	rows := []string{
		`{"id":"e1","created_at":"2026-10-31 10:00:00","type":"created"}`,
		`{"id":"e2","created_at":"2026-10-31 10:00:01","type":"created"}`,
		`{"id":"e3","created_at":"2026-10-31 10:00:01","type":"updated"}`,
		`{"id":"e4","created_at":"2026-10-31 10:00:02","type":"created"}`,
		`{"id":"e5","created_at":"2026-10-31 10:00:03","type":"deleted"}`,
	}
	dir := t.TempDir()
	readErr := errors.New("the second page read failed")
	fake := &eventsPagedRows{lines: rows, err: readErr, errAt: 2}

	written, err := (&Daemon{}).exportEventsPagesWith(context.Background(), osEventsExportOps(), "gt", dir, 2, fake.readPage)
	if err == nil {
		t.Fatal("a failed second page reported success")
	}
	if !errors.Is(err, readErr) {
		t.Errorf("error %q does not wrap the read error", err)
	}
	if !strings.Contains(err.Error(), "events") {
		t.Errorf("error %q does not name events", err)
	}
	if written != 2 {
		t.Errorf("written = %d, want the 2 rows of the first page", written)
	}
	if len(fake.calls) != 2 {
		t.Errorf("readPage was called %d time(s), want 2", len(fake.calls))
	}
	if state, stateErr := readEventsExportState(dir); stateErr != nil || state.Rows != written || !state.FullExportedAt.IsZero() {
		t.Errorf("in-progress state = %+v (%v), want %d rows and no full export time", state, stateErr, written)
	}
}

// TestEventsFirstPageFailureKeepsTheExport: a full export whose first page read
// fails returns that error with every events shard in dir byte for byte as it
// was (gt-ncsugp).
func TestEventsFirstPageFailureKeepsTheExport(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	shards := []struct{ name, line string }{
		{"events.jsonl", `{"id":"old1","created_at":"2026-10-30 10:00:00"}`},
		{"events.2.jsonl", `{"id":"old2","created_at":"2026-10-30 10:00:01"}`},
	}
	for _, s := range shards {
		writeEventsShard(t, dir, s.name, s.line)
	}
	readErr := errors.New("the first page read failed")
	written, err := (&Daemon{}).exportEventsPagesWith(context.Background(), osEventsExportOps(), "gt", dir, 2, (&eventsPagedRows{err: readErr}).readPage)
	if err == nil || !errors.Is(err, readErr) {
		t.Fatalf("export error = %v, want one wrapping %v", err, readErr)
	}
	if written != 0 {
		t.Errorf("written = %d, want 0", written)
	}
	for _, s := range shards {
		got, err := os.ReadFile(filepath.Join(dir, s.name))
		if err != nil {
			t.Fatalf("reading %s: %v", s.name, err)
		}
		if string(got) != s.line {
			t.Errorf("%s = %q, want %q", s.name, got, s.line)
		}
	}
	paths, err := jsonlShardPaths(dir, "events")
	if err != nil {
		t.Fatalf("listing the events export after the failure: %v", err)
	}
	if len(paths) != len(shards) {
		t.Errorf("the export holds shards %v, want only the %d it had", paths, len(shards))
	}
}

// TestExportEventsPagesStops: the paged read stops before a page when its ctx
// is done, returning the rows already written with the in-progress state of the
// last page written, so the next cycle reads the table again (gt-lnz787).
func TestExportEventsPagesStops(t *testing.T) {
	t.Parallel()
	rows := []string{
		`{"id":"e1","created_at":"2026-10-31 10:00:00","type":"created"}`,
		`{"id":"e2","created_at":"2026-10-31 10:00:01","type":"created"}`,
		`{"id":"e3","created_at":"2026-10-31 10:00:01","type":"updated"}`,
		`{"id":"e4","created_at":"2026-10-31 10:00:02","type":"created"}`,
		`{"id":"e5","created_at":"2026-10-31 10:00:03","type":"deleted"}`,
	}

	t.Run("a cancel after the first page", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		fake := &eventsPagedRows{lines: rows}
		readPage := func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error) {
			page, err := fake.readPage(afterCreatedAt, afterID, limit)
			cancel()
			return page, err
		}
		written, err := (&Daemon{}).exportEventsPagesWith(ctx, osEventsExportOps(), "gt", dir, 2, readPage)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("export error = %v, want context.Canceled", err)
		}
		for _, want := range []string{"events", "2 rows"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not name %q", err, want)
			}
		}
		if written != 2 {
			t.Errorf("written = %d, want 2", written)
		}
		if len(fake.calls) != 1 {
			t.Errorf("page reads = %d, want 1", len(fake.calls))
		}
		if state, stateErr := readEventsExportState(dir); stateErr != nil || state.Rows != written || !state.FullExportedAt.IsZero() {
			t.Errorf("in-progress state = %+v (%v), want %d rows and no full export time", state, stateErr, written)
		}
	})

	t.Run("a ctx that is already done", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		fake := &eventsPagedRows{lines: rows}
		written, err := (&Daemon{}).exportEventsPagesWith(ctx, osEventsExportOps(), "gt", dir, 2, fake.readPage)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("export error = %v, want context.Canceled", err)
		}
		if written != 0 {
			t.Errorf("written = %d, want 0", written)
		}
		if len(fake.calls) != 0 {
			t.Errorf("page reads = %d, want none", len(fake.calls))
		}
		if _, err := os.Stat(eventsExportStatePath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the state file was written: %v", err)
		}
	})
}

// eventsPageExport is the page reader's table exporter: it records each call's
// query and directory and writes the rows the query admits as one shard there.
type eventsPageExport struct {
	rows       []string
	skipWrite  bool // report the rows but write no shard
	skipEvents bool // report the events rows but write no events shard
	err        error
	calls      int
	dirs       []string
	queries    []string
}

func (f *eventsPageExport) export(table string, q beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
	f.calls++
	f.dirs = append(f.dirs, dir)
	inline, err := q.Inline()
	if err != nil {
		return 0, err
	}
	f.queries = append(f.queries, inline)
	switch {
	case table == "event_last" && f.err != nil:
		return 0, f.err
	case table == "event_last" && f.skipWrite:
		return min(len(f.rows), 1), nil
	case table == "event_last":
		return writeEventsLast(dir, f.rows)
	case table == "event_count":
		return 1, os.WriteFile(filepath.Join(dir, table+".jsonl"), []byte(fmt.Sprintf("{\"n\":%d}\n", len(f.rows))), 0644)
	}
	rows := f.rows
	if table == eventsSizesTable {
		if rows, err = eventsSizeLines(f.rows); err != nil {
			return 0, err
		}
	}
	if f.err != nil {
		return 0, f.err
	}
	if rows, err = matchEventRows(inline, rows); err != nil {
		return 0, err
	}
	if len(rows) == 0 || f.skipWrite || (table == "events" && f.skipEvents) {
		return len(rows), nil
	}
	body := strings.Join(rows, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, table+".jsonl"), []byte(body), 0644); err != nil {
		return 0, err
	}
	return len(rows), nil
}

func matchEventRows(text string, rows []string) ([]string, error) {
	var kept []string
	for _, line := range rows {
		row, err := parseEventRow(line)
		if err != nil {
			return nil, err
		}
		if eventsRowPastKeyset(text, eventsTestRow{id: row.id, createdAt: row.createdAt}) {
			kept = append(kept, line)
		}
	}
	if limit, ok := eventsQueryLimit(text); ok && len(kept) > limit {
		kept = kept[:limit]
	}
	return kept, nil
}

// firstRowRead returns a table-name test that reports true for the first
// "events" row statement of a page, the one after its size read, and false for
// every other call, so a test counts pages rather than row statements.
func firstRowRead() func(table string) bool {
	afterSizes := false
	return func(table string) bool {
		switch table {
		case eventsSizesTable:
			afterSizes = true
		case "events":
			if afterSizes {
				afterSizes = false
				return true
			}
		}
		return false
	}
}

func writeInlineSizes(dir, text string, lines []string, rowBytes int) (int, error) {
	matched, err := matchEventRows(text, lines)
	if err != nil {
		return 0, err
	}
	var body strings.Builder
	for _, line := range matched {
		row, err := parseEventRow(line)
		if err != nil {
			return 0, err
		}
		fmt.Fprintf(&body, `{"id":%q,"created_at":%q,"value_bytes":%d}`+"\n", row.id, row.createdAt, rowBytes)
	}
	return len(matched), os.WriteFile(filepath.Join(dir, "event_sizes.jsonl"), []byte(body.String()), 0644)
}

func mustInline(t *testing.T, q beadsql.Query) string {
	t.Helper()
	text, err := q.Inline()
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// eventsPageReaderDaemon is a daemon on a temp town, and its gt events export dir.
// Its notifier only records, so an alert never reaches `gt escalate`: a test that
// drives a counted full pass builds through this or backupTestDaemon, because
// the count check alerts.
func eventsPageReaderDaemon(t *testing.T) (*Daemon, string) {
	t.Helper()
	town := t.TempDir()
	repo, _ := JsonlBackupRepo(town, nil)
	return &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0), notifier: notifyfake.New()}, filepath.Join(repo, "gt")
}

// TestEventsPageReader: the production page reader exports one events page
// into the export's staging directory, returns its rows, and removes it (gt-mjw5a7).
func TestEventsPageReader(t *testing.T) {
	t.Parallel()
	rows := []string{
		eventsLine("e1", "2026-10-31 10:00:00"),
		eventsLine("e2", "2026-10-31 10:00:01"),
		eventsLine("e3", "2026-10-31 10:00:01"),
	}
	const (
		bound = "2026-10-30 10:00:00"
		id    = "11111111-1111-1111-1111-111111111111"
	)

	t.Run("returns the exported rows in order", func(t *testing.T) {
		t.Parallel()
		d, _ := eventsPageReaderDaemon(t)
		exp := &eventsPageExport{rows: rows}
		page, err := d.eventsPageReader("gt", "/data", time.Minute, exp.export)(bound, id, 3)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		var got []string
		for _, row := range page {
			got = append(got, string(row))
		}
		if !slices.Equal(got, rows) {
			t.Errorf("page = %q, want %q", got, rows)
		}
	})

	t.Run("reads the page built from the bound and limit", func(t *testing.T) {
		t.Parallel()
		d, _ := eventsPageReaderDaemon(t)
		exp := &eventsPageExport{rows: rows}
		if _, err := d.eventsPageReader("gt", "/data", time.Minute, exp.export)(bound, id, 3); err != nil {
			t.Fatalf("read: %v", err)
		}
		// The cursor has an id, so both walks send Group at the cursor, After past it, then Group at the page-end tie.
		lastTie := "2026-10-31 10:00:01"
		want := []string{
			mustInline(t, beadsql.BackupEventsGroupSizes("gt", bound, id, 3)),
			mustInline(t, beadsql.BackupEventsAfterSizes("gt", bound, 3)),
			mustInline(t, beadsql.BackupEventsGroupSizes("gt", lastTie, "", 2)),
			mustInline(t, beadsql.BackupEventsGroupCut("gt", bound, id, 3)),
			mustInline(t, beadsql.BackupEventsAfterCut("gt", bound, 3)),
			mustInline(t, beadsql.BackupEventsGroupCut("gt", lastTie, "", 2)),
		}
		if !slices.Equal(exp.queries, want) {
			t.Errorf("queries = %q, want the sizes walk then the page walk %q", exp.queries, want)
		}
	})

	t.Run("stages the read in the events export's incoming directory and removes it", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		for _, tc := range []struct {
			name   string
			patrol *DaemonPatrolConfig
		}{
			{"the default repo", nil},
			{"a configured repo", &DaemonPatrolConfig{Patrols: &PatrolsConfig{JsonlGitBackup: &JsonlGitBackupConfig{GitRepo: filepath.Join(t.TempDir(), "backup")}}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				d := &Daemon{config: &Config{TownRoot: town}, patrolConfig: tc.patrol}
				exp := &eventsPageExport{rows: rows}
				if _, err := d.eventsPageReader("gt", "/data", time.Minute, exp.export)(bound, id, 3); err != nil {
					t.Fatalf("read: %v", err)
				}
				repo, _ := JsonlBackupRepo(town, tc.patrol)
				if want, got := filepath.Join(repo, "gt", eventsIncomingDir), filepath.Dir(exp.dirs[0]); got != want {
					t.Errorf("stage parent = %s, want %s", got, want)
				}
				if _, err := os.Stat(exp.dirs[0]); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the stage %s survived the read: %v", exp.dirs[0], err)
				}
			})
		}
	})

	t.Run("an export of no rows is an empty page", func(t *testing.T) {
		t.Parallel()
		d, _ := eventsPageReaderDaemon(t)
		exp := &eventsPageExport{}
		page, err := d.eventsPageReader("gt", "/data", time.Minute, exp.export)(bound, id, 3)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if len(page) != 0 {
			t.Errorf("page = %q, want none", page)
		}
	})

	t.Run("a failed export is an error", func(t *testing.T) {
		t.Parallel()
		d, _ := eventsPageReaderDaemon(t)
		exp := &eventsPageExport{err: errors.New("the dolt read timed out")}
		if _, err := d.eventsPageReader("gt", "/data", time.Minute, exp.export)(bound, id, 3); err == nil || !strings.Contains(err.Error(), "the dolt read timed out") {
			t.Errorf("read error = %v, want the export's error", err)
		}
	})

	t.Run("an export reporting rows it did not write is refused", func(t *testing.T) {
		t.Parallel()
		d, _ := eventsPageReaderDaemon(t)
		exp := &eventsPageExport{rows: rows, skipEvents: true}
		if _, err := d.eventsPageReader("gt", "/data", time.Minute, exp.export)(bound, id, 3); err == nil {
			t.Error("an export that reported rows but wrote none was read as a page")
		}
	})

	t.Run("a page it cannot stage is refused", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			db    string
			block bool // a file where the incoming directory belongs
		}{
			{"a database name outside the town", "../gt", false},
			{"an incoming directory in the way", "gt", true},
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
				exp := &eventsPageExport{rows: rows}
				if _, err := d.eventsPageReader(tc.db, "/data", time.Minute, exp.export)(bound, id, 3); err == nil {
					t.Error("a page was read")
				}
				if exp.calls != 0 {
					t.Errorf("the export was asked for %d page(s), want none", exp.calls)
				}
			})
		}
	})

	t.Run("large payloads are read in more than one page statement", func(t *testing.T) {
		t.Parallel()
		// The sizes report each row over half the 128 MiB bound, so one row fits a statement.
		const rowBytes = 80 << 20
		lines := []string{
			eventsLine("11111111-1111-1111-1111-111111111111", "2026-10-31 10:00:00"),
			eventsLine("11111111-1111-1111-1111-111111111112", "2026-10-31 10:00:01"),
		}
		d, _ := eventsPageReaderDaemon(t)
		statements := 0
		export := func(table string, q beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
			text, err := q.Inline()
			if err != nil {
				return 0, err
			}
			if table == eventsSizesTable {
				return writeInlineSizes(dir, text, lines, rowBytes)
			}
			statements++
			rows, err := matchEventRows(text, lines)
			if err != nil {
				return 0, err
			}
			if len(rows) == 0 {
				return 0, nil
			}
			return len(rows), os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Join(rows, "\n")+"\n"), 0644)
		}
		page, err := d.eventsPageReader("gt", "/data", time.Minute, export)("", "", len(lines))
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		var got []string
		for _, row := range page {
			got = append(got, string(row))
		}
		if !slices.Equal(got, lines) || statements < 2 {
			t.Errorf("page = %q after %d events statement(s), want every row once in order %q and more than one statement", got, statements, lines)
		}
	})
}

// TestEventsPageReaderSharesBudget: the size read and the chunks of one page
// share the page's budget: each statement is given what the ones before it left
// on the clock, and a page with none left starts no statement (gt-cqpufa).
func TestEventsPageReaderSharesBudget(t *testing.T) {
	t.Parallel()
	const rowBytes = 80 << 20 // two rows this size are two chunks under the 128 MiB bound
	lines := []string{
		eventsLine("11111111-1111-1111-1111-111111111111", "2026-10-31 10:00:00"),
		eventsLine("11111111-1111-1111-1111-111111111112", "2026-10-31 10:00:01"),
	}
	for _, tc := range []struct {
		name          string
		cost          time.Duration // what each statement takes on the fake clock
		statementErr  error         // returned by the events page statement
		wantBudgets   []time.Duration
		wantErr       string
		wantBudgetErr bool
	}{
		// The sizes read sends two statements and the two chunks five (the walk), seven of 5s each: 60s down to 30s.
		{name: "a later chunk is given less than the first", cost: 5 * time.Second, wantBudgets: []time.Duration{time.Minute, 55 * time.Second, 50 * time.Second, 45 * time.Second, 40 * time.Second, 35 * time.Second, 30 * time.Second}},
		{name: "a spent budget stops the page before the next statement", cost: time.Minute, wantBudgets: []time.Duration{time.Minute}, wantErr: "the events page spent its 1m0s budget", wantBudgetErr: true},
		{name: "a failed statement with budget left is not a budget refusal", cost: 10 * time.Second, statementErr: errors.New("the dolt read timed out"), wantBudgets: []time.Duration{time.Minute, 50 * time.Second, 40 * time.Second}, wantErr: "the dolt read timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := eventsPageReaderDaemon(t)
			clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
			d.clock = clk
			var budgets []time.Duration
			export := func(table string, q beadsql.Query, dir, _ string, budget time.Duration) (int, error) {
				budgets = append(budgets, budget)
				clk.Advance(tc.cost)
				if table == "events" && tc.statementErr != nil {
					return 0, tc.statementErr
				}
				text, err := q.Inline()
				if err != nil {
					return 0, err
				}
				if table == eventsSizesTable {
					return writeInlineSizes(dir, text, lines, rowBytes)
				}
				rows, err := matchEventRows(text, lines)
				if err != nil {
					return 0, err
				}
				if len(rows) == 0 {
					return 0, nil
				}
				return len(rows), os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Join(rows, "\n")+"\n"), 0644)
			}
			_, err := d.eventsPageReader("gt", "/data", time.Minute, export)("", "", len(lines))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("read: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("read error = %v, want one containing %q", err, tc.wantErr)
			}
			if got := errors.Is(err, errEventsPageBudget); got != tc.wantBudgetErr {
				t.Errorf("errors.Is(read error, errEventsPageBudget) = %v, want %v (error: %v)", got, tc.wantBudgetErr, err)
			}
			if !slices.Equal(budgets, tc.wantBudgets) {
				t.Errorf("statement budgets = %v, want %v", budgets, tc.wantBudgets)
			}
		})
	}
}

// TestEventsPageReaderSizeQueryFailsNoFallback: a failed size query or a size row without value_bytes fails the page naming the events table, and no events page statement is sent (gt-65ttwz).
func TestEventsPageReaderSizeQueryFailsNoFallback(t *testing.T) {
	t.Parallel()
	boom := errors.New("the size read timed out")
	const row = `{"id":"e1","created_at":"2026-10-31 10:00:00"}`
	for _, tc := range []struct {
		name  string
		sizes func(dir string) (int, error)
		err   error
	}{
		{"a failed size query", func(string) (int, error) { return 0, boom }, boom},
		{"a size row without value_bytes", func(dir string) (int, error) {
			return 1, os.WriteFile(filepath.Join(dir, "event_sizes.jsonl"), []byte(row+"\n"), 0644)
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := eventsPageReaderDaemon(t)
			eventsReads := 0
			export := func(table string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
				if table == eventsSizesTable {
					return tc.sizes(dir)
				}
				eventsReads++
				return 0, nil
			}
			_, err := d.eventsPageReader("gt", "/data", time.Minute, export)("", "", 3)
			if err == nil || (tc.err != nil && !errors.Is(err, tc.err)) || !strings.Contains(err.Error(), "events table") {
				t.Fatalf("read error = %v, want one naming the events table and wrapping %v", err, tc.err)
			}
			if eventsReads != 0 {
				t.Errorf("the events page query was sent %d time(s), want none", eventsReads)
			}
		})
	}
}

// TestEventsFullExportLogsValueBytes: a full pass logs the pages, rows and
// value bytes it appended when it completes or stops, counting only appended
// pages.
func TestEventsFullExportLogsValueBytes(t *testing.T) {
	t.Parallel()
	id := func(n int) string { return fmt.Sprintf("11111111-1111-1111-1111-11111111111%d", n) }
	rows := []eventsTestRow{{id(1), "2026-10-31 10:00:00"}, {id(2), "2026-10-31 10:00:01"}, {id(3), "2026-10-31 10:00:02"}, {id(4), "2026-10-31 10:00:03"}}
	values := map[string]eventsValues{
		id(1): {oldValue: "a", newValue: "bb", comment: "ccc"}, // 6
		id(2): {oldValue: "dddd"},                              // 4
		id(3): {newValue: "eeeeeeeee"},                         // 9
		id(4): {oldValue: "x", newValue: "y", comment: "z"},    // 3
	}
	// Pages of two rows: page 1 is 6+4=10 value bytes, page 2 is 9+3=12.
	for _, tc := range []struct {
		name        string
		advance     bool // charge 10s per statement; the budget stops after page 1
		wantErr     error
		pages, rows int
		valueBytes  int64
	}{
		{"completed", false, nil, 2, 4, 22},
		{"stopped", true, errEventsExportPartial, 1, 2, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, dir := eventsPageReaderDaemon(t)
			clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
			d.clock = clk
			var logs strings.Builder
			d.logger = log.New(&logs, "", 0)
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			table := (&eventsTableFake{rows: rows, values: values}).exporter(t, nil)
			exportTable := func(name string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
				if tc.advance {
					clk.Advance(10 * time.Second)
				}
				return table(name, q, stage, dataDir, budget)
			}
			// The last-row read and page 1's four statements take 50s; the clock is charged per statement.
			_, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", 50*time.Second, 2, 0, exportTable)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("export error = %v, want %v", err, tc.wantErr)
			}
			want := fmt.Sprintf("jsonl_git_backup: gt/events: full export appended %d pages, %d rows, %d value bytes", tc.pages, tc.rows, tc.valueBytes)
			if text := logs.String(); strings.Count(text, "full export appended") != 1 || !strings.Contains(text, want) {
				t.Errorf("log = %q, want one line %q", text, want)
			}
		})
	}
}

// TestEventsFullExportCarriesTheByteBound: a bound given to a full pass reaches
// its page loop and is named in the pass's log line; rows are unchanged (gt-5j6k1n).
func TestEventsFullExportCarriesTheByteBound(t *testing.T) {
	t.Parallel()
	id := func(n int) string { return fmt.Sprintf("11111111-1111-1111-1111-11111111111%d", n) }
	rows := []eventsTestRow{
		{id(1), "2026-10-31 10:00:00"}, {id(2), "2026-10-31 10:00:01"},
		{id(3), "2026-10-31 10:00:02"}, {id(4), "2026-10-31 10:00:03"},
	}
	values := map[string]eventsValues{
		id(1): {oldValue: "a", newValue: "bb", comment: "ccc"},
		id(2): {oldValue: "dddd"},
		id(3): {newValue: "eeeeeeeee"},
		id(4): {oldValue: "x", newValue: "y", comment: "z"},
	}
	d, dir := eventsPageReaderDaemon(t)
	clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
	d.clock = clk
	var logs strings.Builder
	d.logger = log.New(&logs, "", 0)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	table := (&eventsTableFake{rows: rows, values: values}).exporter(t, nil)
	written, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", 40*time.Second, 2, 123, table)
	if err != nil || written != 4 {
		t.Fatalf("export = %d, %v; want 4 rows and no error", written, err)
	}
	if got, want := eventsExportIDs(t, dir), []string{id(1), id(2), id(3), id(4)}; !slices.Equal(got, want) {
		t.Errorf("export holds %v, want every row once %v", got, want)
	}
	want := "jsonl_git_backup: gt/events: full export appended 2 pages, 4 rows, 22 value bytes, byte bound 123"
	if text := logs.String(); strings.Count(text, "full export appended") != 1 || !strings.Contains(text, want) {
		t.Errorf("log = %q, want one line %q", text, want)
	}
}

// TestEventsFullExportStopsAtTheByteBound: a full pass stops after the page
// whose value bytes reach the bound and reports the export in progress, and
// the next call continues it from the checkpoint; a first page over the bound
// is still appended, and a table that ends on the page reaching the bound
// completes in that call (gt-xcvoz4).
func TestEventsFullExportStopsAtTheByteBound(t *testing.T) {
	t.Parallel()
	id := func(n int) string { return fmt.Sprintf("11111111-1111-1111-1111-11111111111%d", n) }
	newPass := func(t *testing.T, rowCount, width int) (*Daemon, string, jsonlTableExporter, *int) {
		t.Helper()
		d, dir := eventsPageReaderDaemon(t)
		d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		rows := make([]eventsTestRow, rowCount)
		values := make(map[string]eventsValues, rowCount)
		for i := range rows {
			rows[i] = eventsTestRow{id(i + 1), fmt.Sprintf("2026-10-31 10:00:%02d", i)}
			values[id(i+1)] = eventsValues{oldValue: strings.Repeat("v", width)}
		}
		table := (&eventsTableFake{rows: rows, values: values}).exporter(t, nil)
		first := firstRowRead()
		reads := 0
		return d, dir, func(name string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
			if first(name) {
				reads++
			}
			return table(name, q, stage, dataDir, budget)
		}, &reads
	}

	t.Run("stops at the bound and continues next call", func(t *testing.T) {
		t.Parallel()
		// Seven rows in pages of two: 10-byte pages 1-3 and a 5-byte page 4; a 15-byte bound stops after page 2.
		d, dir, exportTable, reads := newPass(t, 7, 5)
		written, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 2, 15, exportTable)
		if written != 4 || !errors.Is(err, errEventsExportPartial) {
			t.Fatalf("first call = %d rows, %v; want 4 rows and errEventsExportPartial", written, err)
		}
		if *reads != 2 {
			t.Errorf("first call read %d page(s), want 2", *reads)
		}
		if got, want := eventsExportIDs(t, dir), []string{id(1), id(2), id(3), id(4)}; !slices.Equal(got, want) {
			t.Errorf("export after the stop holds %v, want %v", got, want)
		}
		written, err = d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 2, 15, exportTable)
		if written != 7 || err != nil {
			t.Fatalf("second call = %d rows, %v; want 7 rows and no error", written, err)
		}
		if *reads != 4 {
			t.Errorf("the pass read %d page(s), want 4", *reads)
		}
		if got, want := eventsExportIDs(t, dir), []string{id(1), id(2), id(3), id(4), id(5), id(6), id(7)}; !slices.Equal(got, want) {
			t.Errorf("export after the second call holds %v, want %v", got, want)
		}
	})

	t.Run("a first page larger than the bound is still appended", func(t *testing.T) {
		t.Parallel()
		// Pages of 200 value bytes against a 50-byte bound: the first page is appended and the call stops.
		d, dir, exportTable, reads := newPass(t, 4, 100)
		written, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 2, 50, exportTable)
		if written != 2 || !errors.Is(err, errEventsExportPartial) {
			t.Fatalf("call = %d rows, %v; want 2 rows and errEventsExportPartial", written, err)
		}
		if *reads != 1 {
			t.Errorf("the call read %d page(s), want 1", *reads)
		}
		if got, want := eventsExportIDs(t, dir), []string{id(1), id(2)}; !slices.Equal(got, want) {
			t.Errorf("export holds %v, want %v", got, want)
		}
	})

	t.Run("a table ending on the page reaching the bound completes", func(t *testing.T) {
		t.Parallel()
		// Pages of 10 and 5 value bytes: the 15-byte bound is reached on the last, short page.
		d, dir, exportTable, reads := newPass(t, 3, 5)
		written, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 2, 15, exportTable)
		if written != 3 || err != nil {
			t.Fatalf("call = %d rows, %v; want 3 rows and no error", written, err)
		}
		if *reads != 2 {
			t.Errorf("the call read %d page(s), want 2", *reads)
		}
	})

	t.Run("a full-size last page reaching the bound completes", func(t *testing.T) {
		t.Parallel()
		// Four rows in pages of two, each page 10 value bytes: the 20-byte bound is reached on the full-size last page.
		d, dir, exportTable, reads := newPass(t, 4, 5)
		written, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 2, 20, exportTable)
		if written != 4 || err != nil {
			t.Fatalf("call = %d rows, %v; want 4 rows and no error", written, err)
		}
		if *reads != 2 {
			t.Errorf("the call read %d page(s), want 2", *reads)
		}
	})
}

// TestEventsFullPassCountsStoredValueBytes: the byte bound takes the size read's
// answer, each row's stored bytes, not the cut bytes a page sends: 100000 bytes a
// row stops after the first page of two rows, where 8193 a row would read the
// third (gt-ib5d21).
func TestEventsFullPassCountsStoredValueBytes(t *testing.T) {
	t.Parallel()
	id := func(n int) string { return fmt.Sprintf("11111111-1111-1111-1111-11111111111%d", n) }
	d, dir := eventsPageReaderDaemon(t)
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	table := (&eventsTableFake{rows: []eventsTestRow{{id(1), "2026-10-31 10:00:00"}, {id(2), "2026-10-31 10:00:01"}, {id(3), "2026-10-31 10:00:02"}}}).exporter(t, nil)
	exportTable := func(name string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
		n, err := table(name, q, stage, dataDir, budget)
		if err != nil || name != eventsSizesTable || n == 0 {
			return n, err
		}
		text, err := q.Inline()
		if err != nil {
			return 0, err
		}
		// The fake's rows carry no values, so each size is 0 to rewrite.
		perRow := "100000" // the stored bytes of each row
		if strings.Contains(text, "LEFT(") {
			perRow = "8193"
		}
		path := filepath.Join(stage, eventsSizesTable+".jsonl")
		body, err := os.ReadFile(path)
		if err != nil {
			return 0, err
		}
		return n, os.WriteFile(path, []byte(strings.ReplaceAll(string(body), `"value_bytes":0}`, `"value_bytes":`+perRow+"}")), 0644)
	}
	written, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 2, 50000, exportTable)
	if written != 2 || !errors.Is(err, errEventsExportPartial) {
		t.Fatalf("call = %d rows, %v; want 2 rows and errEventsExportPartial after the first page's 200000 stored bytes", written, err)
	}
}

// TestExportAllEventsAtTheByteBound: through exportAllEventsToJsonlWith, the
// cycle's value bound completes a pass whose full-size last page reaches it and
// leaves the state in progress when one more row follows (gt-xcvoz4).
func TestExportAllEventsAtTheByteBound(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	stamp := func(sec int) string { return base.Add(time.Duration(sec) * time.Second).Format("2006-01-02 15:04:05") }
	uuid := func(i int) string { return fmt.Sprintf("00000000-0000-0000-0000-%012d", i) }
	for _, tc := range []struct {
		name     string
		rowCount int
		wantFull bool
	}{
		{"a full-size last page reaching the bound completes", eventsFullPageRows, true},
		{"one row more stays in progress", eventsFullPageRows + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows := make([]eventsTestRow, tc.rowCount)
			for i := range rows {
				rows[i] = eventsTestRow{uuid(i), stamp(i)}
			}
			d, dir := eventsPageReaderDaemon(t)
			var logs strings.Builder
			d.logger = log.New(&logs, "", 0)
			d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 16, 0, 0, 0, time.UTC))
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			table := (&eventsTableFake{rows: rows}).exporter(t, nil)
			exportTable := func(name string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
				n, err := table(name, q, stage, dataDir, budget)
				if err != nil || name != eventsSizesTable {
					return n, err
				}
				path := filepath.Join(stage, eventsSizesTable+".jsonl")
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("reading the fake size read: %v", err)
				}
				// One row of 134217729 stored value bytes is one over the
				// statement bound, so it is read alone, and reaches the cycle
				// bound by itself.
				const zero = `"value_bytes":0`
				if !strings.Contains(string(body), zero) {
					t.Fatalf("the fake size read holds no zero row")
				}
				body = []byte(strings.Replace(string(body), zero, `"value_bytes":134217729`, 1))
				if err := os.WriteFile(path, body, 0644); err != nil {
					t.Fatalf("rewriting the fake size read: %v", err)
				}
				return n, nil
			}

			n, err := d.exportAllEventsToJsonlWith(osEventsExportOps(), "gt", dir, "/data", time.Minute, exportTable)
			state, stateErr := readEventsExportState(dir)
			if stateErr != nil {
				t.Fatalf("reading the state: %v", stateErr)
			}
			if state.Rows != eventsFullPageRows {
				t.Errorf("state.Rows = %d, want the %d rows of the first page", state.Rows, eventsFullPageRows)
			}
			if want := "events table: a row of 134217729 bytes is over the 134217728 byte bound and is read alone"; !strings.Contains(logs.String(), want) {
				t.Errorf("the over-bound size row was not read alone: logs = %q", logs.String())
			}
			if tc.wantFull {
				if err != nil || n != tc.rowCount {
					t.Fatalf("export = %d rows, %v; want %d rows and no error", n, err, tc.rowCount)
				}
				if state.FullExportedAt.IsZero() {
					t.Errorf("state = %+v, want FullExportedAt set", state)
				}
				return
			}
			if !errors.Is(err, errEventsExportPartial) {
				t.Fatalf("export = %d rows, %v; want errEventsExportPartial", n, err)
			}
			if !state.FullExportedAt.IsZero() {
				t.Errorf("state.FullExportedAt = %v, want zero for an export in progress", state.FullExportedAt)
			}
		})
	}
}

// TestExportAllEventsPageRows: a full export asks for pages of 500 rows on the
// page-size read and the page read (gt-2leu30).
func TestExportAllEventsPageRows(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	rows := make([]eventsTestRow, 500)
	for i := range rows {
		rows[i] = eventsTestRow{fmt.Sprintf("00000000-0000-0000-0000-%012d", i), base.Add(time.Duration(i) * time.Second).Format("2006-01-02 15:04:05")}
	}
	d, dir := eventsPageReaderDaemon(t)
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 16, 0, 0, 0, time.UTC))
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	table := (&eventsTableFake{rows: rows}).exporter(t, nil)
	var asks []string
	exportTable := func(name string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
		if name == "events" || name == eventsSizesTable {
			text, err := q.Inline()
			if err != nil {
				t.Fatalf("events query: %v", err)
			}
			asks = append(asks, text)
		}
		return table(name, q, stage, dataDir, budget)
	}
	if _, err := d.exportAllEventsToJsonlWith(osEventsExportOps(), "gt", dir, "/data", time.Minute, exportTable); err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(asks) == 0 {
		t.Fatal("the export ran no events query")
	}
	last, lastID := rows[len(rows)-1].createdAt, rows[len(rows)-1].id
	// The row read walks the page: After for the created_at bound, then Group for the tie at its end.
	want := []string{mustInline(t, beadsql.BackupEventsAfterSizes("gt", "", 500)), mustInline(t, beadsql.BackupEventsGroupSizes("gt", last, "", 1)), mustInline(t, beadsql.BackupEventsAfterCut("gt", "", 500)), mustInline(t, beadsql.BackupEventsGroupCut("gt", last, "", 1)), mustInline(t, beadsql.BackupEventsGroupSizes("gt", last, lastID, 500)), mustInline(t, beadsql.BackupEventsAfterSizes("gt", last, 500))}
	if !slices.Equal(asks, want) {
		t.Errorf("the export ran queries %q, want %q", asks, want)
	}
}

// TestExportEventsFullPaged: the full export reads the table page by page into
// dir's shards, and every page is charged to the one budget (gt-zchz8m).
func TestExportEventsFullPaged(t *testing.T) {
	t.Parallel()
	// A page's keyset id must be an events row id, a UUID.
	id := func(n int) string { return fmt.Sprintf("11111111-1111-1111-1111-11111111111%d", n) }
	rows := []string{
		eventsLine(id(1), "2026-10-31 10:00:00"),
		eventsLine(id(2), "2026-10-31 10:00:01"),
		eventsLine(id(3), "2026-10-31 10:00:01"),
		eventsLine(id(4), "2026-10-31 10:00:02"),
		eventsLine(id(5), "2026-10-31 10:00:03"),
	}
	stopped, stop := context.WithCancel(context.Background())
	stop()

	for _, tc := range []struct {
		name          string
		ctx           context.Context // the daemon's; nil as in a daemon that never ran
		pageTime      time.Duration   // what each page's export takes
		wantBudgets   []time.Duration
		wantWritten   int
		wantErr       string
		wantBudgetErr bool
	}{
		{
			// Pages of 2 take 4, 6 and 5 statements; the clock moves only on step 2, 5 and 8 of the row walks.
			name:        "five rows in pages of two",
			pageTime:    20 * time.Second,
			wantBudgets: []time.Duration{time.Minute, time.Minute, time.Minute, time.Minute, 40 * time.Second, 40 * time.Second, 40 * time.Second, 40 * time.Second, 40 * time.Second, 40 * time.Second, 20 * time.Second, 20 * time.Second, 20 * time.Second, 20 * time.Second, 20 * time.Second},
			wantWritten: 5,
		},
		{
			// Pages of 2 take 4 and 6 statements before the budget is spent; the clock moves only on row walks 2 and 5.
			name:          "the pages spend the budget",
			pageTime:      30 * time.Second,
			wantBudgets:   []time.Duration{time.Minute, time.Minute, time.Minute, time.Minute, 30 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second},
			wantWritten:   4,
			wantErr:       "spent its 1m0s budget",
			wantBudgetErr: true,
		},
		{name: "the daemon is stopping", ctx: stopped, wantErr: context.Canceled.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, dir := eventsPageReaderDaemon(t)
			clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
			d.clock, d.ctx = clk, tc.ctx
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			exp := &eventsPageExport{rows: rows}
			var budgets []time.Duration
			lastQuery, err := beadsql.BackupEventsLast("gt").Inline()
			if err != nil {
				t.Fatal(err)
			}
			eventsCalls := 0
			exportTable := func(table string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
				if table == "event_last" {
					// The last-row read is not a page: it spends none of the pages' budget.
					return exp.export(table, q, stage, dataDir, budget)
				}
				// The sizes read and the events read share one page's budget and clock.
				budgets = append(budgets, budget)
				n, err := exp.export(table, q, stage, dataDir, budget)
				if table == "events" {
					// A page's row walk ends on events calls 2, 5 and 8.
					if eventsCalls++; eventsCalls == 2 || eventsCalls == 5 || eventsCalls == 8 {
						clk.Advance(tc.pageTime)
					}
				}
				return n, err
			}

			written, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 2, 0, exportTable)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("export: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("export error = %v, want %q", err, tc.wantErr)
			}
			if got := errors.Is(err, errEventsPageBudget); got != tc.wantBudgetErr {
				t.Errorf("errors.Is(export error, errEventsPageBudget) = %v, want %v (error: %v)", got, tc.wantBudgetErr, err)
			}
			if written != tc.wantWritten {
				t.Errorf("written = %d, want %d", written, tc.wantWritten)
			}
			if !slices.Equal(budgets, tc.wantBudgets) {
				t.Errorf("page budgets = %v, want %v", budgets, tc.wantBudgets)
			}
			t1, t2 := "2026-10-31 10:00:01", "2026-10-31 10:00:02"
			// A stopping daemon reads no page.
			wantQueries := []string{lastQuery}
			if len(tc.wantBudgets) > 0 {
				wantQueries = append(wantQueries, mustInline(t, beadsql.BackupEventsAfterSizes("gt", "", 2)), mustInline(t, beadsql.BackupEventsGroupSizes("gt", t1, "", 1)), mustInline(t, beadsql.BackupEventsAfterCut("gt", "", 2)), mustInline(t, beadsql.BackupEventsGroupCut("gt", t1, "", 1)))
			}
			// Page 1 sends four statements, then page 2's six.
			if len(tc.wantBudgets) > 4 {
				wantQueries = append(wantQueries, mustInline(t, beadsql.BackupEventsGroupSizes("gt", t1, id(2), 2)), mustInline(t, beadsql.BackupEventsAfterSizes("gt", t1, 1)), mustInline(t, beadsql.BackupEventsGroupSizes("gt", t2, "", 1)), mustInline(t, beadsql.BackupEventsGroupCut("gt", t1, id(2), 2)), mustInline(t, beadsql.BackupEventsAfterCut("gt", t1, 1)), mustInline(t, beadsql.BackupEventsGroupCut("gt", t2, "", 1)))
			}
			// Pages 1 and 2 send ten statements, then page 3's five.
			if len(tc.wantBudgets) > 10 {
				wantQueries = append(wantQueries, mustInline(t, beadsql.BackupEventsGroupSizes("gt", t2, id(4), 2)), mustInline(t, beadsql.BackupEventsAfterSizes("gt", t2, 2)), mustInline(t, beadsql.BackupEventsGroupCut("gt", t2, id(4), 1)), mustInline(t, beadsql.BackupEventsAfterCut("gt", t2, 1)), mustInline(t, beadsql.BackupEventsGroupCut("gt", "2026-10-31 10:00:03", "", 1)))
			}
			if !slices.Equal(exp.queries, wantQueries) {
				t.Errorf("queries = %q, want %q", exp.queries, wantQueries)
			}
			if got := eventsExportLines(t, dir); !slices.Equal(got, rows[:tc.wantWritten]) {
				t.Errorf("the export holds %q, want %q", got, rows[:tc.wantWritten])
			}
		})
	}
}

// TestExportEventsFullPagedPageFails: a page that fails mid-read makes the full
// export return that error, keeps the rows of the pages read before it, and
// leaves the in-progress state of those rows (gt-5gf9r5, gt-9vzmjf).
func TestExportEventsFullPagedPageFails(t *testing.T) {
	t.Parallel()
	// A page's keyset id must be an events row id, a UUID.
	id := func(n int) string { return fmt.Sprintf("11111111-1111-1111-1111-11111111111%d", n) }
	rows := []string{
		eventsLine(id(1), "2026-10-31 10:00:00"),
		eventsLine(id(2), "2026-10-31 10:00:01"),
		eventsLine(id(3), "2026-10-31 10:00:01"),
		eventsLine(id(4), "2026-10-31 10:00:02"),
		eventsLine(id(5), "2026-10-31 10:00:03"),
	}
	const pageRows = 2
	readErr := errors.New("the dolt read timed out")

	for _, tc := range []struct {
		name        string
		failAt      int // the 1-based events page read that fails
		wantWritten int
		wantLines   []string
	}{
		{"the first page fails", 1, 0, nil},
		{"the second page fails", 2, 2, rows[:2]},
		{"a later page fails", 3, 4, rows[:4]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, dir := eventsPageReaderDaemon(t)
			d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			exp := &eventsPageExport{rows: rows}
			first := firstRowRead()
			eventsCalls := 0
			exportTable := func(table string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
				if first(table) {
					if eventsCalls++; eventsCalls == tc.failAt {
						return 0, readErr
					}
				}
				return exp.export(table, q, stage, dataDir, budget)
			}

			written, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, pageRows, 0, exportTable)
			if err == nil {
				t.Fatalf("a page that failed at position %d reported success", tc.failAt)
			}
			if !errors.Is(err, readErr) {
				t.Errorf("error %q does not wrap the page read error", err)
			}
			if errors.Is(err, errEventsPageBudget) {
				t.Errorf("a failed page statement with budget left matched errEventsPageBudget: %v", err)
			}
			if !strings.Contains(err.Error(), "events") {
				t.Errorf("error %q does not name events", err)
			}
			if written != tc.wantWritten {
				t.Errorf("written = %d, want %d", written, tc.wantWritten)
			}
			if got := eventsExportLines(t, dir); !slices.Equal(got, tc.wantLines) {
				t.Errorf("the export holds %q, want %q", got, tc.wantLines)
			}
			state, stateErr := readEventsExportState(dir)
			if tc.wantWritten == 0 && !errors.Is(stateErr, os.ErrNotExist) {
				t.Errorf("a pass that read no page left state %+v (%v), want none", state, stateErr)
			}
			if tc.wantWritten > 0 && (stateErr != nil || state.Rows != tc.wantWritten || !state.FullExportedAt.IsZero()) {
				t.Errorf("in-progress state = %+v (%v), want %d rows and no full export time", state, stateErr, tc.wantWritten)
			}
		})
	}
}

// TestExportAllEventsShortReadRefused: a full export whose pages end before the
// events table's last row fails with the guard's error and writes no state, so
// the next cycle reads the table again (gt-t3qxlo).
func TestExportAllEventsShortReadRefused(t *testing.T) {
	t.Parallel()
	id := func(n int) string { return fmt.Sprintf("11111111-1111-1111-1111-11111111111%d", n) }
	rows := []eventsTestRow{{id(1), "2026-10-31 10:00:00"}, {id(2), "2026-10-31 10:00:01"}, {id(3), "2026-10-31 10:00:02"}, {id(4), "2026-10-31 10:00:03"}}
	// The pages read a filtered table without its last row; the last-row read sees all of it.
	pages, all := &eventsTableFake{rows: rows[:3]}, &eventsTableFake{rows: rows}
	exportTable := func(table string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
		if table == "event_last" {
			return all.exporter(t, nil)(table, q, stage, dataDir, budget)
		}
		return pages.exporter(t, nil)(table, q, stage, dataDir, budget)
	}
	d, dir := eventsPageReaderDaemon(t)
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}

	if _, err := d.exportAllEventsToJsonlWith(osEventsExportOps(), "gt", dir, "/data", time.Minute, exportTable); err == nil || !strings.Contains(err.Error(), "before its last row") {
		t.Errorf("error = %v, want the guard's refusal of the short page", err)
	}
	if _, err := os.Stat(eventsExportStatePath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the state file was written: %v", err)
	}
}

// TestExportEventsFullPagedLastRowFails: a last-row read that fails, reports a
// row it did not stage, or stages two rows fails the export before any page is
// read (gt-t3qxlo).
func TestExportEventsFullPagedLastRowFails(t *testing.T) {
	t.Parallel()
	readErr := errors.New("the dolt read timed out")
	line1 := eventsLine("11111111-1111-1111-1111-111111111111", "2026-10-31 10:00:00")
	line2 := eventsLine("11111111-1111-1111-1111-111111111112", "2026-10-31 10:00:01")
	for _, tc := range []struct {
		name string
		last jsonlTableExporter
	}{
		{"the read fails", func(string, beadsql.Query, string, string, time.Duration) (int, error) { return 0, readErr }},
		{"a row is reported but not staged", func(string, beadsql.Query, string, string, time.Duration) (int, error) { return 1, nil }},
		{"two rows are staged", func(_ string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
			return 2, os.WriteFile(filepath.Join(dir, "event_last.jsonl"), []byte(line1+"\n"+line2+"\n"), 0644)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, dir := eventsPageReaderDaemon(t)
			d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
			pageReads := 0
			exportTable := func(table string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
				if table != "event_last" {
					pageReads++
					return 0, nil
				}
				return tc.last(table, q, stage, dataDir, budget)
			}
			if _, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 2, 0, exportTable); err == nil || !strings.Contains(err.Error(), "events table") {
				t.Errorf("error = %v, want the last-row failure naming the events table", err)
			}
			if pageReads != 0 {
				t.Errorf("the read asked for %d page(s), want none", pageReads)
			}
		})
	}
}

// TestExportEventsFullPagedEmptyTable: a table with no rows exports no rows,
// no error, and one empty shard (gt-t3qxlo, gt-ncsugp).
func TestExportEventsFullPagedEmptyTable(t *testing.T) {
	t.Parallel()
	d, dir := eventsPageReaderDaemon(t)
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
	if written, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 2, 0, (&eventsTableFake{}).exporter(t, nil)); err != nil || written != 0 {
		t.Errorf("written = %d, error = %v; want no rows and no error", written, err)
	}
	paths, err := jsonlShardPaths(dir, "events")
	if err != nil {
		t.Fatalf("listing the events export: %v", err)
	}
	if len(paths) != 1 || filepath.Base(paths[0]) != "events.jsonl" {
		t.Fatalf("the empty export holds %v, want one events.jsonl shard", paths)
	}
	if data, err := os.ReadFile(paths[0]); err != nil || len(data) != 0 {
		t.Errorf("events.jsonl holds %q (read error %v), want an empty shard", data, err)
	}
}

// TestEventsLastRowFailures: every failure branch of eventsLastRow returns no
// keys and an error naming the database or the bad name, before a page is read
// (gt-t3qxlo).
func TestEventsLastRowFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		db       string
		budget   time.Duration
		block    bool // a file where the database's repo directory belongs
		export   jsonlTableExporter
		noExport bool // the exporter must not be called
		wantErr  string
	}{
		{
			name:     "an invalid database name",
			db:       "bad;name",
			budget:   time.Minute,
			noExport: true,
			wantErr:  `invalid database name "bad;name"`,
		},
		{
			name:     "no budget left",
			db:       "hq",
			budget:   0,
			noExport: true,
			wantErr:  "hq: the last-row read of the events table has no budget left",
		},
		{
			name:    "a stage that cannot be created",
			db:      "hq",
			budget:  time.Minute,
			block:   true,
			wantErr: "hq: creating the events last-row stage",
		},
		{
			name:   "a stage that cannot be listed",
			db:     "hq",
			budget: time.Minute,
			export: func(_ string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
				return 0, os.RemoveAll(dir)
			},
			wantErr: "hq: reading the last row of the events table",
		},
		{
			name:   "a staged row that cannot be read",
			db:     "hq",
			budget: time.Minute,
			export: func(_ string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
				if err := os.Mkdir(filepath.Join(dir, "event_last.jsonl"), 0755); err != nil {
					return 0, err
				}
				return 1, nil
			},
			wantErr: "hq: reading the last row of the events table",
		},
		{
			name:   "a row that has no keys",
			db:     "hq",
			budget: time.Minute,
			export: func(_ string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
				return 1, os.WriteFile(filepath.Join(dir, "event_last.jsonl"), []byte("{}\n"), 0644)
			},
			wantErr: "hq: the last row of the events table",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			repo, _ := JsonlBackupRepo(town, nil)
			if tc.block {
				if err := os.MkdirAll(repo, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(repo, tc.db), []byte("in the way"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			exportTable := func(table string, q beadsql.Query, dir, dataDir string, budget time.Duration) (int, error) {
				calls++
				if tc.export == nil {
					return 0, nil
				}
				return tc.export(table, q, dir, dataDir, budget)
			}
			d := &Daemon{config: &Config{TownRoot: town}}
			createdAt, id, err := d.eventsLastRow(tc.db, "/data", tc.budget, exportTable)
			if createdAt != "" || id != "" {
				t.Errorf("keys = (%q, %q), want empty", createdAt, id)
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want one containing %q", err, tc.wantErr)
			}
			if tc.noExport && calls != 0 {
				t.Errorf("the exporter was called %d time(s), want none", calls)
			}
		})
	}
}

// TestEventsFullPassCheckpointsEachPage: a fresh full pass checkpoints every
// page; failing on the third leaves the state of the two pages written.
func TestEventsFullPassCheckpointsEachPage(t *testing.T) {
	t.Parallel()
	rows := []string{
		eventsLine("e1", "2026-10-31 10:00:00"), eventsLine("e2", "2026-10-31 10:00:01"),
		eventsLine("e3", "2026-10-31 10:00:01"), eventsLine("e4", "2026-10-31 10:00:02"),
	}
	now := time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC)
	d := &Daemon{clock: clockwork.NewFakeClockAt(now)}
	dir := t.TempDir()
	readErr := errors.New("the third page read failed")
	written, err := d.exportEventsPagesWith(context.Background(), osEventsExportOps(), "gt", dir, 2, (&eventsPagedRows{lines: rows, err: readErr, errAt: 3}).readPage)
	if err == nil || !errors.Is(err, readErr) || written != 4 {
		t.Fatalf("export = %d, %v; want 4 rows and an error wrapping %v", written, err, readErr)
	}
	state, err := readEventsExportState(dir)
	if err != nil {
		t.Fatalf("reading the in-progress state: %v", err)
	}
	lines := eventsExportLines(t, dir)
	if state.Rows != len(lines) || len(lines) != 4 || state.LastCreatedAt != "2026-10-31 10:00:02" || !slices.Equal(state.BoundaryIDs, []string{"e4"}) ||
		!state.FullStartedAt.Equal(now) || !state.FullExportedAt.IsZero() {
		t.Errorf("state = %+v, want 4 rows ending at e4 (2026-10-31 10:00:02), started %v, not exported", state, now)
	}
}

// TestEventsFullPassStateWriteFailsStopsPass: a failing state write stops the pass.
func TestEventsFullPassStateWriteFailsStopsPass(t *testing.T) {
	t.Parallel()
	stateErr := errors.New("the state disk is full")
	rows := []string{eventsLine("e1", "2026-10-31 10:00:00"), eventsLine("e2", "2026-10-31 10:00:01")}
	writes := 0
	pageFails := osEventsExportOps()
	pageFails.writeFile = func(name string, data []byte, perm os.FileMode) error {
		if filepath.Base(name) == eventsExportStateName+".tmp" {
			if writes++; writes == 2 {
				return stateErr
			}
		}
		return os.WriteFile(name, data, perm)
	}
	for _, tc := range []struct {
		name    string
		ops     eventsExportOps
		written int
	}{
		{"the first checkpoint fails", eventsOpsWithWriteFile(stateErr), 0},
		{"a page checkpoint fails", pageFails, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			fake := &eventsPagedRows{lines: rows}
			written, err := (&Daemon{}).exportEventsPagesWith(context.Background(), tc.ops, "gt", dir, 2, fake.readPage)
			if err == nil || !errors.Is(err, stateErr) {
				t.Fatalf("error = %v, want one wrapping %v", err, stateErr)
			}
			if written != tc.written || len(fake.calls) != 1 {
				t.Errorf("written = %d after %d page reads, want %d and 1", written, len(fake.calls), tc.written)
			}
		})
	}
}

// TestEventsFullExportResumesFromCheckpoint: a pass that fails on its third page
// is continued by the next call from the second page's last row, keeping
// FullStartedAt and writing every row once.
func TestEventsFullExportResumesFromCheckpoint(t *testing.T) {
	t.Parallel()
	id := func(n int) string { return fmt.Sprintf("11111111-1111-1111-1111-11111111111%d", n) }
	rows := []eventsTestRow{
		{id(1), "2026-10-31 10:00:00"}, {id(2), "2026-10-31 10:00:01"}, {id(3), "2026-10-31 10:00:01"},
		{id(4), "2026-10-31 10:00:02"}, {id(5), "2026-10-31 10:00:03"},
	}
	d, dir := eventsPageReaderDaemon(t)
	clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
	d.clock = clk
	started := clk.Now()
	var logs strings.Builder
	d.logger = log.New(&logs, "", 0)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	fake := &eventsTableFake{rows: rows}
	table := fake.exporter(t, nil)
	readErr := errors.New("the third page read failed")
	first := firstRowRead()
	eventsCalls := 0
	exportTable := func(name string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
		if first(name) {
			if eventsCalls++; eventsCalls == 3 {
				return 0, readErr
			}
		}
		return table(name, q, stage, dataDir, budget)
	}
	written, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 2, 0, exportTable)
	if err == nil || !errors.Is(err, readErr) || written != 4 {
		t.Fatalf("first pass = %d, %v; want 4 rows and %v", written, err, readErr)
	}
	state, err := readEventsExportState(dir)
	if err != nil {
		t.Fatalf("reading the checkpoint: %v", err)
	}
	if !state.FullStartedAt.Equal(started) || state.Rows != 4 || !state.FullExportedAt.IsZero() {
		t.Errorf("checkpoint = %+v, want 4 rows started %v and unfinished", state, started)
	}
	if got := eventsExportIDs(t, dir); !slices.Equal(got, []string{id(1), id(2), id(3), id(4)}) {
		t.Errorf("export after the failed pass holds %v, want the first two pages", got)
	}
	logs.Reset()
	clk.Advance(5 * time.Minute)
	written, err = d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 2, 0, exportTable)
	if err != nil || written != 5 {
		t.Fatalf("continued pass = %d, %v; want 5 rows and no error", written, err)
	}
	// The continuation is the sixth of eight queries: five walked statements precede it.
	if got := rowQueries(fake.queries); len(got) != 8 || !strings.Contains(got[5], rows[3].createdAt) || !strings.Contains(got[5], rows[3].id) {
		t.Errorf("page queries = %q, want the continuation from (%s, %s)", got, rows[3].createdAt, rows[3].id)
	}
	wantIDs := []string{id(1), id(2), id(3), id(4), id(5)}
	if got := eventsExportIDs(t, dir); !slices.Equal(got, wantIDs) {
		t.Errorf("export holds %v, want every row once %v", got, wantIDs)
	}
	state, err = readEventsExportState(dir)
	if err != nil {
		t.Fatalf("reading the continued state: %v", err)
	}
	if !state.FullStartedAt.Equal(started) || state.Rows != 5 || !state.FullExportedAt.IsZero() {
		t.Errorf("continued state = %+v, want 5 rows started %v and unfinished", state, started)
	}
	if text := logs.String(); strings.Contains(text, "starting the full export") || !strings.Contains(text, "full export appended 1 pages, 1 rows, 0 value bytes") {
		t.Errorf("resumed pass logged %q, want only the appended-page line", text)
	}
}

// TestEventsDiscardedCheckpointStartsFreshAndLogs: every checkpoint refusal
// starts a fresh pass from the first row and logs the database and the
// refusal's constant.
func TestEventsDiscardedCheckpointStartsFreshAndLogs(t *testing.T) {
	t.Parallel()
	const id, fresh, at = "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222", "2026-10-31 10:00:00"
	now := time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T, dir string)
		reason string
	}{
		{"unreadable state", func(t *testing.T, dir string) {
			writeEventsShard(t, dir, "events.jsonl", eventsLine(id, at))
			if err := os.WriteFile(eventsExportStatePath(dir), []byte("not json"), 0644); err != nil {
				t.Fatal(err)
			}
		}, eventsResumeRefusedUnreadableState},
		{"mismatch", func(t *testing.T, dir string) {
			writeEventsShard(t, dir, "events.jsonl", eventsLine(id, at))
			if err := writeEventsExportState(dir, eventsExportState{Version: eventsExportStateVersion, LastCreatedAt: at, Rows: 2, FullStartedAt: now}); err != nil {
				t.Fatal(err)
			}
		}, eventsResumeRefusedMismatch},
		{"unreadable last line", func(t *testing.T, dir string) {
			writeEventsShard(t, dir, "events.jsonl", "not a row")
			if err := writeEventsExportState(dir, eventsExportState{Version: eventsExportStateVersion, LastCreatedAt: at, Rows: 1, FullStartedAt: now}); err != nil {
				t.Fatal(err)
			}
		}, eventsResumeRefusedUnreadableLastLine},
		{"boundary disagrees with the last line", func(t *testing.T, dir string) {
			writeEventsShard(t, dir, "events.jsonl", eventsLine(id, at))
			if err := writeEventsExportState(dir, eventsExportState{Version: eventsExportStateVersion, LastCreatedAt: "2026-10-31 10:00:01", BoundaryIDs: []string{id}, Rows: 1, FullStartedAt: now}); err != nil {
				t.Fatal(err)
			}
		}, eventsResumeRefusedBoundaryDisagrees},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, dir := eventsPageReaderDaemon(t)
			d.clock = clockwork.NewFakeClockAt(now)
			var logs strings.Builder
			d.logger = log.New(&logs, "", 0)
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			tc.setup(t, dir)
			fake := &eventsTableFake{rows: []eventsTestRow{{fresh, at}}}
			if _, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 2, 0, fake.exporter(t, nil)); err != nil {
				t.Fatalf("fresh pass: %v", err)
			}
			if got := eventsExportIDs(t, dir); !slices.Equal(got, []string{fresh}) {
				t.Errorf("export holds %v, want a fresh pass [%s]", got, fresh)
			}
			if text := logs.String(); !strings.Contains(text, "gt/events") || !strings.Contains(text, tc.reason) {
				t.Errorf("log = %q, want the database and %q", text, tc.reason)
			}
		})
	}
}

// TestContinuedEventsFullExportIsNotSampled: a full export that continues a
// checkpoint is not recorded as a timing sample.
func TestContinuedEventsFullExportIsNotSampled(t *testing.T) {
	t.Parallel()
	const first, next = "11111111-1111-1111-1111-111111111111", "11111111-1111-1111-1111-111111111112"
	now := time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC)
	d, _ := eventsPageReaderDaemon(t)
	clk := clockwork.NewFakeClockAt(now)
	d.clock = clk
	dir := t.TempDir()
	writeEventsShard(t, dir, "events.jsonl", eventsLine(first, "2026-10-31 10:00:00"))
	if err := writeEventsExportState(dir, eventsExportState{Version: eventsExportStateVersion, LastCreatedAt: "2026-10-31 10:00:00", BoundaryIDs: []string{first}, Rows: 1, FullStartedAt: now}); err != nil {
		t.Fatal(err)
	}
	fake := &eventsTableFake{rows: []eventsTestRow{{first, "2026-10-31 10:00:00"}, {next, "2026-10-31 10:00:01"}}}
	table := fake.exporter(t, nil)
	n, err := d.exportAllEventsToJsonlWith(osEventsExportOps(), "hq", dir, t.TempDir(), time.Minute, func(name string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
		clk.Advance(time.Second)
		return table(name, q, stage, dataDir, budget)
	})
	if err != nil || n != 2 {
		t.Fatalf("continued export = %d, %v; want 2 rows and no error", n, err)
	}
	if _, _, sampled := d.jsonlRates.PerRow("hq", "events"); sampled {
		t.Error("a continued full export was sampled")
	}
}

// TestEventsFullExportOverBudgetCompletesInCycles: budget-stopped calls partial, other errors ordinary (gt-piquja).
func TestEventsFullExportOverBudgetCompletesInCycles(t *testing.T) {
	t.Parallel()
	id := func(n int) string { return fmt.Sprintf("11111111-1111-1111-1111-11111111111%d", n) }
	rows := []eventsTestRow{
		{id(1), "2026-10-31 10:00:00"}, {id(2), "2026-10-31 10:00:01"}, {id(3), "2026-10-31 10:00:01"},
		{id(4), "2026-10-31 10:00:02"}, {id(5), "2026-10-31 10:00:03"},
	}
	const statementCost, pageRows = 10 * time.Second, 2
	started := time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC)
	pageErr := errors.New("the dolt read timed out")
	for _, tc := range []struct {
		name       string
		budget     time.Duration
		resume     bool // seed a one-row in-progress checkpoint first
		failEvents int  // the 1-based events page whose first row statement fails
		wantCalls  int
		wantRows   int
		wantErr    error
		wantOrd    bool
	}{
		// 70s is the last-row read plus the six statements of a page resumed inside a tie, 10s each.
		{name: "a budget of two pages completes in cycles", budget: 70 * time.Second, wantCalls: 3, wantRows: 5, wantErr: errEventsExportPartial},
		{name: "budget spent before any page", budget: 5 * time.Second, wantCalls: 1, wantErr: errEventsPageBudget, wantOrd: true},
		{name: "resumed budget spent before any page", budget: 5 * time.Second, resume: true, wantCalls: 1, wantRows: 1, wantErr: errEventsPageBudget, wantOrd: true},
		{name: "a page error with budget left", budget: time.Hour, failEvents: 2, wantCalls: 1, wantRows: 2, wantErr: pageErr, wantOrd: true},
		// 135s is after the 130s at which the third page's row read starts, before the 140s at which it would end.
		{name: "a page error once the budget is spent", budget: 135 * time.Second, failEvents: 3, wantCalls: 2, wantRows: 5, wantErr: pageErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, dir := eventsPageReaderDaemon(t)
			clk := clockwork.NewFakeClockAt(started)
			d.clock = clk
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			if tc.resume {
				writeEventsShard(t, dir, "events.jsonl", eventsLine(id(1), "2026-10-31 10:00:00"))
				if err := writeEventsExportState(dir, eventsExportState{Version: eventsExportStateVersion, LastCreatedAt: "2026-10-31 10:00:00", BoundaryIDs: []string{id(1)}, Rows: 1, FullStartedAt: started}); err != nil {
					t.Fatal(err)
				}
			}
			table := (&eventsTableFake{rows: rows}).exporter(t, nil)
			first := firstRowRead()
			eventsCalls := 0
			exportTable := func(name string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
				clk.Advance(statementCost)
				if first(name) {
					if eventsCalls++; eventsCalls == tc.failEvents {
						return 0, pageErr
					}
				}
				return table(name, q, stage, dataDir, budget)
			}
			var err error
			var written, calls int
			for ; calls < len(rows)+1; calls++ {
				written, err = d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", tc.budget, pageRows, 0, exportTable)
				if err == nil || tc.wantOrd {
					if tc.wantOrd && (errors.Is(err, errEventsExportPartial) || !errors.Is(err, tc.wantErr)) {
						t.Fatalf("error = %v, want an ordinary error matching %v", err, tc.wantErr)
					}
					calls++
					break
				}
				if !errors.Is(err, errEventsExportPartial) || !errors.Is(err, tc.wantErr) {
					t.Fatalf("call %d error = %v, want one matching errEventsExportPartial and %v", calls+1, err, tc.wantErr)
				}
				if !strings.HasPrefix(err.Error(), "gt: ") || !strings.Contains(err.Error(), fmt.Sprintf("%d rows so far", written)) ||
					!strings.Contains(err.Error(), started.Add(statementCost).Format(time.RFC3339)) {
					t.Errorf("call %d error = %v, want the database, %d rows so far and started %s", calls+1, err, written, started.Add(statementCost).Format(time.RFC3339))
				}
			}
			if calls != tc.wantCalls || written != tc.wantRows || (!tc.wantOrd && err != nil) {
				t.Errorf("completed in %d call(s) with %d rows and error %v, want %d call(s), %d rows and %v", calls, written, err, tc.wantCalls, tc.wantRows, tc.wantErr)
			}
			if got, want := eventsExportIDs(t, dir), []string{id(1), id(2), id(3), id(4), id(5)}[:tc.wantRows]; !slices.Equal(got, want) {
				t.Errorf("export holds %v, want %v", got, want)
			}
		})
	}
}

// TestEventsFullExportCountRead: a completed full events export logs its rows
// beside the live count through its last row, equal or not, and a count read
// that fails or returns no number is logged while the export still succeeds
// (gt-yyys42). More live rows and a failed or unreadable check raise the
// per-database alert; an equal or lower count clears it (gt-dkqkkt).
func TestEventsFullExportCountRead(t *testing.T) {
	t.Parallel()
	const (
		id1 = "11111111-1111-1111-1111-111111111111"
		id2 = "11111111-1111-1111-1111-111111111112"
		at  = "2026-10-31 10:00:01"
	)
	rows := []eventsTestRow{{id1, "2026-10-31 10:00:00"}, {id2, at}}
	ptr := func(n int) *int { return &n }
	write := func(body string, reported int) func(string) (int, error) {
		return func(dir string) (int, error) {
			if err := os.WriteFile(filepath.Join(dir, "event_count.jsonl"), []byte(body), 0644); err != nil {
				return 0, err
			}
			return reported, nil
		}
	}
	for _, tc := range []struct {
		name      string
		count     *int // the fake's live count; nil answers with the exported rows
		countFn   func(dir string) (int, error)
		zero      bool // the events table is empty
		block     bool // a file where the count stage belongs
		wantCount int
		wantDiff  int
		wantErr   string
	}{
		{name: "equal counts", wantCount: 2, wantDiff: 0},
		{name: "a zero-row export with rows in the table", zero: true, count: ptr(3), wantCount: 3, wantDiff: 3},
		{name: "a zero-row export of an empty table", zero: true, count: ptr(0)},
		{name: "a zero-row export whose count read fails", zero: true, countFn: func(string) (int, error) { return 0, errors.New("the count read timed out") }, wantErr: "the count read timed out"},
		{name: "a zero-row export whose count row has no n", zero: true, countFn: write("{}\n", 1), wantErr: "the count row has no n"},
		{name: "more live rows than exported", count: ptr(4), wantCount: 4, wantDiff: 2},
		{name: "fewer live rows than exported", count: ptr(1), wantCount: 1, wantDiff: -1},
		{name: "a numeric string count", countFn: write("{\"n\":\"2\"}\n", 1), wantCount: 2, wantDiff: 0},
		{name: "a read that fails", countFn: func(string) (int, error) { return 0, errors.New("the count read timed out") }, wantErr: "the count read timed out"},
		{name: "a read that stages no row", countFn: write("", 0), wantErr: "reported 0 rows and staged 0, want one"},
		{name: "a read that reports another row count", countFn: write("{\"n\":3}\n", 0), wantErr: "reported 0 rows and staged 1, want one"},
		{name: "a read that stages two rows", countFn: write("{\"n\":1}\n{\"n\":2}\n", 2), wantErr: "reported 2 rows and staged 2, want one"},
		{name: "a stage that cannot be listed", countFn: func(dir string) (int, error) { return 0, os.RemoveAll(dir) }, wantErr: "no such file or directory"},
		{name: "a staged row that cannot be read", countFn: func(dir string) (int, error) { return 1, os.Mkdir(filepath.Join(dir, "event_count.jsonl"), 0755) }, wantErr: "is a directory"},
		{name: "a malformed row", countFn: write("{\n", 1), wantErr: "unexpected end of JSON input"},
		{name: "a row with no n", countFn: write("{}\n", 1), wantErr: "the count row has no n"},
		{name: "a non-numeric string n", countFn: write("{\"n\":\"abc\"}\n", 1), wantErr: `the count row's n "abc" is not a number`},
		{name: "a non-number n", countFn: write("{\"n\":true}\n", 1), wantErr: "the count row's n true is not a number"},
		{name: "a stage that cannot be created", block: true, wantErr: "creating the events count stage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, dir := eventsPageReaderDaemon(t)
			clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
			d.clock = clk
			var logs strings.Builder
			d.logger = log.New(&logs, "", 0)
			rec := d.notifier.(*notifyfake.Recorder)
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			if tc.block {
				repo, _ := JsonlBackupRepo(d.config.TownRoot, nil)
				stage := filepath.Join(repo, "hq", eventsIncomingDir, "count")
				if err := os.MkdirAll(filepath.Dir(stage), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(stage, []byte("in the way"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			exported := rows
			if tc.zero {
				exported = nil
			}
			table := (&eventsTableFake{rows: exported, count: tc.count}).exporter(t, nil)
			var countBudget time.Duration
			var countQuery string
			exportTable := func(name string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
				if name == "event_count" {
					countBudget = budget
					inline, err := q.Inline()
					if err != nil {
						t.Fatalf("event_count query: %v", err)
					}
					countQuery = inline
					if tc.countFn != nil {
						return tc.countFn(stage)
					}
				}
				n, err := table(name, q, stage, dataDir, budget)
				if name == "events" {
					text, inlineErr := q.Inline()
					if inlineErr != nil {
						t.Fatalf("events query: %v", inlineErr)
					}
					// The walk's last row statement is the Group re-read of the tie at the page's end.
					if eventsQueryGroupPattern.MatchString(text) {
						clk.Advance(budget) // the table budget is spent by the pass's last row statement
					}
				}
				return n, err
			}
			n, err := d.exportAllEventsToJsonlWith(osEventsExportOps(), "hq", dir, "/data", 30*time.Second, exportTable)
			state, stateErr := readEventsExportState(dir)
			wantAt := at
			if tc.zero {
				wantAt = ""
			}
			if err != nil || n != len(exported) || stateErr != nil || state.Rows != len(exported) || state.FullExportedAt.IsZero() || state.LastCreatedAt != wantAt {
				t.Fatalf("export = %d rows, %v; state = %+v (%v); want %d rows and the pass recorded complete at %s", n, err, state, stateErr, len(exported), wantAt)
			}
			if !tc.block && countBudget != time.Minute {
				t.Errorf("count read budget = %s, want its own %s, not what the table budget left", countBudget, time.Minute)
			}
			key := alertKeyJSONLEventsShort + "hq"
			escalations, clears := rec.Escalations(), rec.Clears()
			switch {
			case tc.wantErr != "":
				if len(escalations) != 1 || escalations[0].Escalation.Fingerprint != key || !strings.Contains(escalations[0].Escalation.Reason, tc.wantErr) {
					t.Errorf("escalations = %+v, want one %s alert carrying %q", escalations, key, tc.wantErr)
				} else if reason := escalations[0].Escalation.Reason; !strings.Contains(reason, "the next weekly full pass writes any missing rows again") || strings.Contains(reason, "within 24 hours") {
					t.Errorf("alert reason = %q, want the next weekly full pass wording and no 24-hour promise", reason)
				}
			case tc.wantCount > len(exported):
				if len(escalations) != 1 || escalations[0].Escalation.Fingerprint != key || len(clears) != 0 {
					t.Fatalf("escalations = %+v, clears = %+v; want one %s alert and no clear", escalations, clears, key)
				}
				wantParts := []string{fmt.Sprintf("hq: %d rows are missing from the export", tc.wantDiff), "the next weekly full pass writes them again"}
				if strings.Contains(escalations[0].Escalation.Reason, "within 24 hours") {
					t.Errorf("alert reason = %q, want no 24-hour promise", escalations[0].Escalation.Reason)
				}
				if tc.zero {
					wantParts = append(wantParts, "wrote 0 rows", fmt.Sprintf("the live table holds %d", tc.wantCount))
				} else {
					wantParts = append(wantParts, fmt.Sprintf("wrote %d rows, the live table holds %d through", len(exported), tc.wantCount), fmt.Sprintf("(%s, %s)", at, id2))
				}
				for _, want := range wantParts {
					if !strings.Contains(escalations[0].Escalation.Reason, want) {
						t.Errorf("alert reason = %q, want it to contain %q", escalations[0].Escalation.Reason, want)
					}
				}
			default:
				if len(escalations) != 0 || len(clears) != 1 || !slices.Equal(clears[0].Fingerprints, []string{key}) {
					t.Errorf("escalations = %+v, clears = %+v; want none and one clear of %s", escalations, clears, key)
				}
			}
			if tc.wantErr == "" {
				if got := strings.Count(logs.String(), "full export wrote"); got != 1 {
					t.Errorf("logs hold %d count lines, want one: %q", got, logs.String())
				}
				line := fmt.Sprintf("jsonl_git_backup: hq/events: full export wrote %d rows, live count through (%q, %q) is %d, difference %d", len(exported), at, id2, tc.wantCount, tc.wantDiff)
				if tc.zero {
					line = fmt.Sprintf("jsonl_git_backup: hq/events: full export wrote 0 rows, the live table holds %d rows", tc.wantCount)
				}
				if !strings.Contains(logs.String(), line) {
					t.Errorf("logs = %q, want %q", logs.String(), line)
				}
				if tc.zero {
					wantQuery, _ := beadsql.BackupEventsCount("hq").Inline()
					if countQuery != wantQuery {
						t.Errorf("count query = %q, want the unbounded statement %q", countQuery, wantQuery)
					}
				} else if !strings.Contains(countQuery, at) || !strings.Contains(countQuery, id2) {
					t.Errorf("count query = %q, want the bound (%s, %s)", countQuery, at, id2)
				}
				return
			}
			phrase := "counting the live rows through the export's last row"
			if tc.zero {
				phrase = "counting the live rows of a zero-row full export"
			}
			if got := strings.Count(logs.String(), phrase); got != 1 {
				t.Errorf("logs hold %d count-failure lines, want one: %q", got, logs.String())
			}
			if !strings.Contains(logs.String(), tc.wantErr) {
				t.Errorf("logs = %q, want the count error %q", logs.String(), tc.wantErr)
			}
		})
	}
	t.Run("an export whose newest row cannot be read back raises the key", func(t *testing.T) {
		t.Parallel()
		d, dir := eventsPageReaderDaemon(t)
		d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		ops := osEventsExportOps()
		ops.verifyShards = func(table string, paths []string, wantRows int, max int64) error {
			if err := verifyShardPaths(table, paths, wantRows, max); err != nil {
				return err
			}
			return os.WriteFile(paths[len(paths)-1], []byte(eventsLine(id1, "2026-10-31 10:00:00")+"\n"+`{"id":""}`+"\n"), 0644)
		}
		n, err := d.exportAllEventsToJsonlWith(ops, "hq", dir, "/data", 30*time.Second, (&eventsTableFake{rows: rows}).exporter(t, nil))
		if err != nil || n != len(rows) {
			t.Fatalf("export = %d rows, %v; want %d rows and no error", n, err, len(rows))
		}
		escalations, clears := d.notifier.(*notifyfake.Recorder).Escalations(), d.notifier.(*notifyfake.Recorder).Clears()
		if len(escalations) != 1 || escalations[0].Escalation.Fingerprint != alertKeyJSONLEventsShort+"hq" || len(clears) != 0 || !strings.Contains(escalations[0].Escalation.Reason, "count check could not run") || !strings.Contains(escalations[0].Escalation.Reason, "row has no id") {
			t.Errorf("escalations = %+v, clears = %+v; want one %s alert saying the count check could not run and row has no id, and no clear", escalations, clears, alertKeyJSONLEventsShort+"hq")
		}
	})
	// runCounts exports rows once per pass on a fresh daemon; a nil count makes
	// that pass's count read fail.
	runCounts := func(t *testing.T, passes []*int) *notifyfake.Recorder {
		t.Helper()
		d, dir := eventsPageReaderDaemon(t)
		d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		table := &eventsTableFake{rows: rows}
		for _, count := range passes {
			table.count = count
			read := table.exporter(t, nil)
			if count == nil {
				read = func(name string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
					if name == "event_count" {
						return 0, errors.New("the count read timed out")
					}
					return table.exporter(t, nil)(name, q, stage, dataDir, budget)
				}
			}
			if n, err := d.exportAllEventsToJsonlWith(osEventsExportOps(), "hq", dir, "/data", 30*time.Second, read); err != nil || n != len(rows) {
				t.Fatalf("export at count %v = %d rows, %v; want %d rows and no error", count, n, err, len(rows))
			}
		}
		return d.notifier.(*notifyfake.Recorder)
	}
	t.Run("a raised key clears when the live count falls below the export", func(t *testing.T) {
		t.Parallel()
		rec := runCounts(t, []*int{ptr(4), ptr(1)})
		key := alertKeyJSONLEventsShort + "hq"
		escalations, clears := rec.Escalations(), rec.Clears()
		if len(escalations) != 1 || escalations[0].Escalation.Fingerprint != key || len(clears) != 1 || !slices.Equal(clears[0].Fingerprints, []string{key}) {
			t.Errorf("escalations = %+v, clears = %+v; want one escalation then one clear of %s", escalations, clears, key)
		}
	})
	t.Run("a raised key stays raised when the next count read fails", func(t *testing.T) {
		t.Parallel()
		rec := runCounts(t, []*int{ptr(4), nil})
		key := alertKeyJSONLEventsShort + "hq"
		escalations, clears := rec.Escalations(), rec.Clears()
		if len(escalations) != 2 || escalations[0].Escalation.Fingerprint != key || escalations[1].Escalation.Fingerprint != key || !strings.Contains(escalations[1].Escalation.Reason, "the count read timed out") || len(clears) != 0 {
			t.Errorf("escalations = %+v, clears = %+v; want the %s alert raised again with the count error and no clear", escalations, clears, key)
		}
	})
}

// TestEventsPriorRows: eventsPriorRows is the rows the last complete export held.
func TestEventsPriorRows(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		state   *eventsExportState
		readErr error
		want    int
	}{
		{"nil state", nil, nil, 0},
		{"read error", &eventsExportState{Rows: 4, FullExportedAt: now}, errors.New("unreadable"), 0},
		{"finished state gives Rows", &eventsExportState{Rows: 7, PriorRows: 3, FullExportedAt: now}, nil, 7},
		{"unfinished state gives PriorRows", &eventsExportState{Rows: 2, PriorRows: 7}, nil, 7},
		{"negative finished figure gives 0", &eventsExportState{Rows: -1, FullExportedAt: now}, nil, 0},
		{"negative prior figure gives 0", &eventsExportState{Rows: 2, PriorRows: -1}, nil, 0},
	} {
		if got := eventsPriorRows(tc.state, tc.readErr); got != tc.want {
			t.Errorf("%s: eventsPriorRows = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestEventsFullPassKeepsPriorRows: a full pass over a finished state records
// PriorRows, a resumed pass keeps it, and both partial errors carry it.
func TestEventsFullPassKeepsPriorRows(t *testing.T) {
	t.Parallel()
	const prior = 7
	rows := []eventsTestRow{{"11111111-1111-1111-1111-111111111111", "2026-10-31 10:00:00"}, {"11111111-1111-1111-1111-111111111112", "2026-10-31 10:00:01"}, {"11111111-1111-1111-1111-111111111113", "2026-10-31 10:00:02"}, {"11111111-1111-1111-1111-111111111114", "2026-10-31 10:00:03"}, {"11111111-1111-1111-1111-111111111115", "2026-10-31 10:00:04"}}
	values := map[string]eventsValues{"11111111-1111-1111-1111-111111111111": {oldValue: "12345"}, "11111111-1111-1111-1111-111111111112": {oldValue: "12345"}, "11111111-1111-1111-1111-111111111113": {oldValue: "12345"}, "11111111-1111-1111-1111-111111111114": {oldValue: "12345"}, "11111111-1111-1111-1111-111111111115": {oldValue: "12345"}}
	setup := func(t *testing.T) (*Daemon, *clockwork.FakeClock, string, jsonlTableExporter) {
		t.Helper()
		d, dir := eventsPageReaderDaemon(t)
		clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC))
		d.clock = clk
		mustMkdirAll(t, dir)
		mustNoErr(t, writeEventsExportState(dir, eventsExportState{Version: eventsExportStateVersion, LastCreatedAt: "2026-10-30 10:00:00", BoundaryIDs: []string{"11111111-1111-1111-1111-111111111111"}, Rows: prior, FullExportedAt: time.Date(2026, 10, 30, 10, 0, 0, 0, time.UTC)}))
		return d, clk, dir, (&eventsTableFake{rows: rows, values: values}).exporter(t, nil)
	}
	t.Run("byte bound over a finished state, then a resumed pass", func(t *testing.T) {
		t.Parallel()
		d, _, dir, table := setup(t)
		for call, want := range []int{2, 4} {
			written, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", time.Minute, 2, 5, table)
			var partial eventsExportPartialError
			if written != want || !errors.As(err, &partial) || partial.PriorRows != prior {
				t.Fatalf("call %d = %d rows, %v; want %d rows and a partial error carrying PriorRows %d", call+1, written, err, want, prior)
			}
			state, stateErr := readEventsExportState(dir)
			if stateErr != nil || state.PriorRows != prior || state.Rows != want || !state.FullExportedAt.IsZero() {
				t.Errorf("call %d state = %+v, err = %v; want %d rows in progress with PriorRows %d", call+1, state, stateErr, want, prior)
			}
		}
	})
	t.Run("spent budget carries PriorRows", func(t *testing.T) {
		t.Parallel()
		d, clk, dir, table := setup(t)
		written, err := d.exportEventsFullPaged(osEventsExportOps(), "gt", dir, "/data", 70*time.Second, 2, 0, func(name string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
			clk.Advance(10 * time.Second)
			return table(name, q, stage, dataDir, budget)
		})
		var partial eventsExportPartialError
		if written == 0 || !errors.As(err, &partial) || !errors.Is(err, errEventsExportPartial) || partial.PriorRows != prior {
			t.Fatalf("export = %d rows, %v; want rows written and a partial error carrying PriorRows %d", written, err, prior)
		}
		if state, stateErr := readEventsExportState(dir); stateErr != nil || state.PriorRows != prior {
			t.Errorf("state = %+v, err = %v; want PriorRows %d recorded", state, stateErr, prior)
		}
	})
}
