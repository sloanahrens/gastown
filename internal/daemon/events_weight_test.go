package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/testutil"
)

func writeEventsWeight(t *testing.T, path, body string) {
	t.Helper()
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err == nil {
		err = os.WriteFile(path, []byte(body), 0o600)
	}
	if err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestLoadEventsWeight(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, at string
		wantErr        bool
	}{
		{"missing file is a new record", "", "", false},
		{"unparseable file is an error", "{", ".runtime/events-weight/gt.json", true},
		{"no hours is an error", "{}", ".runtime/events-weight/gt.json", true},
		{"negative bytes are an error", `{"hours":{"2026-12-24T11:00:00Z":{"gt-1":-1}}}`, ".runtime/events-weight/gt.json", true},
		{"unaligned hour key is an error", `{"hours":{"2026-12-24T11:30:00Z":{"gt-1":1}}}`, ".runtime/events-weight/gt.json", true},
		{"offset hour key is an error", `{"hours":{"2026-12-24T12:00:00+01:00":{"gt-1":1}}}`, ".runtime/events-weight/gt.json", true},
		{"unreadable file is an error", "x", ".runtime/events-weight/gt.json/x", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := testutil.PrivateTempDir(t)
			if tc.at != "" {
				writeEventsWeight(t, filepath.Join(town, tc.at), tc.body)
			}
			got, err := LoadEventsWeight(town, "gt")
			if tc.wantErr != (err != nil) || (tc.wantErr && !strings.Contains(err.Error(), "gt: events weight")) || (!tc.wantErr && (got == nil || !got.CountedAt.IsZero() || len(got.Hours) != 0)) {
				t.Fatalf("LoadEventsWeight = %+v, %v; wantErr %v naming gt", got, err, tc.wantErr)
			}
		})
	}
	t.Run("invalid database name is an error", func(t *testing.T) {
		t.Parallel()
		town := testutil.PrivateTempDir(t)
		if _, err := LoadEventsWeight(town, "../x"); err == nil || !strings.Contains(err.Error(), "invalid database name") {
			t.Fatalf("LoadEventsWeight(town, \"../x\") = %v; want invalid database name", err)
		}
	})
}

func TestEventsWeightAdd(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 11, 30, 0, 0, time.UTC)
	hour, old, recent := now.Truncate(time.Hour), now.Add(-25*time.Hour).Truncate(time.Hour), now.Add(-23*time.Hour).Truncate(time.Hour)
	oldSeed := func() map[time.Time]map[string]int64 {
		return map[time.Time]map[string]int64{old: {"gt-1": 7}, recent: {"gt-2": 3}}
	}
	recentSeed := func() map[time.Time]map[string]int64 {
		return map[time.Time]map[string]int64{recent: {"gt-2": 3}}
	}
	for _, tc := range []struct {
		name    string
		seed    func() map[time.Time]map[string]int64
		want    map[time.Time]map[string]int64
		lines   []string
		wantErr bool
	}{
		{"sums line lengths per bead into the hour bucket and drops old buckets", oldSeed, map[time.Time]map[string]int64{recent: {"gt-2": 3}, hour: {"gt-1": 19, "gt-2": 25}}, []string{`{"issue_id":"gt-1"}`, `{"issue_id":"gt-2","n":1}`}, false},
		{"no rows still sets counted_at and drops old buckets", oldSeed, map[time.Time]map[string]int64{recent: {"gt-2": 3}}, nil, false},
		{"a bad line is an error naming the database and leaves the record", recentSeed, map[time.Time]map[string]int64{recent: {"gt-2": 3}}, []string{`{"issue_id":"gt-1"}`, "{"}, true},
		{"a line without issue_id is an error naming the database and leaves the record", recentSeed, map[time.Time]map[string]int64{recent: {"gt-2": 3}}, []string{`{"issue_id":"gt-1"}`, `{"n":1}`}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := &EventsWeight{DB: "gt", Hours: tc.seed()}
			err := w.Add(now, tc.lines)
			okErr := tc.wantErr == (err != nil) && (err == nil || strings.Contains(err.Error(), "gt: events row"))
			okAt := w.CountedAt.IsZero() == tc.wantErr && (tc.wantErr || w.CountedAt.Equal(now))
			if !okErr || !okAt || !reflect.DeepEqual(w.Hours, tc.want) {
				t.Fatalf("Add(%v) = %v at %v, %v; want %v at %v, wantErr %v naming gt: events row", tc.lines, w.Hours, w.CountedAt, err, tc.want, now, tc.wantErr)
			}
		})
	}
}

func TestEventsWeightSave(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 11, 30, 0, 0, time.UTC)
	t.Run("saves and loads back", func(t *testing.T) {
		t.Parallel()
		town := testutil.PrivateTempDir(t)
		w := &EventsWeight{TownRoot: town, DB: "gt"}
		if err := w.Add(now, []string{`{"issue_id":"gt-1"}`}); err != nil {
			t.Fatalf("Add: %v", err)
		}
		if err := w.Save(); err != nil {
			t.Fatalf("Save: %v", err)
		}
		got, err := LoadEventsWeight(town, "gt")
		if err != nil || !got.CountedAt.Equal(now) || !reflect.DeepEqual(got.Hours, w.Hours) {
			t.Fatalf("LoadEventsWeight after Save = %+v, %v; want %v", got, err, w)
		}
	})
	t.Run("a failed save returns its error", func(t *testing.T) {
		t.Parallel()
		town := testutil.PrivateTempDir(t)
		writeEventsWeight(t, filepath.Join(town, ".runtime"), "x")
		if err := (&EventsWeight{TownRoot: town, DB: "gt"}).Save(); err == nil {
			t.Fatal("Save: want error, got nil")
		}
	})
	t.Run("saves a record that never had Add called", func(t *testing.T) {
		t.Parallel()
		town := testutil.PrivateTempDir(t)
		if err := (&EventsWeight{TownRoot: town, DB: "gt"}).Save(); err != nil {
			t.Fatalf("Save: %v", err)
		}
		got, err := LoadEventsWeight(town, "gt")
		if err != nil || got == nil || !got.CountedAt.IsZero() || len(got.Hours) != 0 {
			t.Fatalf("LoadEventsWeight after Save = %+v, %v; want no error and no hours", got, err)
		}
	})
	t.Run("invalid database name is an error", func(t *testing.T) {
		t.Parallel()
		town := testutil.PrivateTempDir(t)
		if err := (&EventsWeight{TownRoot: town, DB: "../x"}).Save(); err == nil || !strings.Contains(err.Error(), "invalid database name") {
			t.Fatalf("Save = %v; want invalid database name", err)
		}
	})
}

func TestAppendNewEventsRecordsEventsWeight(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 31, 10, 5, 0, 0, time.UTC)
	old := `{"counted_at":"2026-10-30T08:00:00Z","hours":{"2026-10-30T08:00:00Z":{"gt-1":7}}}`
	boundary := `{"id":"e1","created_at":"2026-10-31 10:00:00","issue_id":"gt-1"}`
	new1 := `{"id":"e2","created_at":"2026-10-31 10:02:00","issue_id":"gt-1"}`
	new2 := `{"id":"e3","created_at":"2026-10-31 10:02:00","issue_id":"gt-2"}`
	for _, tc := range []struct {
		name, seedPath, seedBody, wantLog, wantStored string
		stage                                         []string
		failSave                                      bool
		wantRows                                      int
		wantHours                                     map[string]int64
	}{
		{"counts each new row once", ".runtime/events-weight/hq.json", "", "", "", []string{boundary, new1, new2}, false, 3, map[string]int64{"gt-1": int64(len(new1)), "gt-2": int64(len(new2))}},
		{"no new rows still moves counted_at", ".runtime/events-weight/hq.json", old, "", "", []string{boundary}, false, 1, nil},
		{"failed load leaves the export and stored file", ".runtime", "x", "reading the events weight", "x", []string{new1}, false, 2, nil},
		{"failed add leaves counted_at stale", ".runtime/events-weight/hq.json", old, "adding to the events weight", old, []string{`{"id":"e2","created_at":"2026-10-31 10:02:00"}`}, false, 2, nil},
		{"failed save leaves counted_at stale", ".runtime/events-weight/hq.json", old, "saving the events weight", old, []string{new1}, true, 2, nil},
		{"unparsable record is replaced", ".runtime/events-weight/hq.json", "{", "replacing the unparsable events weight", "", []string{new1}, false, 2, map[string]int64{"gt-1": int64(len(new1))}},
		{"wrong-shape record is replaced", ".runtime/events-weight/hq.json", `{"hours":[]}`, "replacing the unparsable events weight", "", []string{new1}, false, 2, map[string]int64{"gt-1": int64(len(new1))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logs strings.Builder
			d, _ := backupTestDaemon(t)
			d.clock = clockwork.NewFakeClockAt(now)
			d.logger = log.New(&logs, "", 0)
			town := d.config.TownRoot
			writeEventsWeight(t, filepath.Join(town, tc.seedPath), tc.seedBody)
			dir := t.TempDir()
			seedEventsExport(t, dir, eventsTestRow{"e1", "2026-10-31 10:00:00"})
			state, err := readEventsExportState(dir)
			if err != nil {
				t.Fatalf("reading the seeded state: %v", err)
			}
			ops := osEventsExportOps()
			if tc.failSave {
				ops.saveFn = func(*EventsWeight) error { return os.ErrInvalid }
			}
			rows, err := d.appendNewEventsWith(ops, "hq", dir, t.TempDir(), time.Minute, stagedEventsExport(tc.stage...), state)
			if err != nil || rows != tc.wantRows {
				t.Fatalf("appendNewEventsWith = %d, %v; want %d, nil", rows, err, tc.wantRows)
			}
			if tc.wantLog != "" && !strings.Contains(logs.String(), tc.wantLog) {
				t.Fatalf("logs = %q, want %q", logs.String(), tc.wantLog)
			}
			if tc.wantStored != "" {
				got, err := os.ReadFile(filepath.Join(town, tc.seedPath))
				if err != nil || string(got) != tc.wantStored {
					t.Fatalf("stored %s = %q, %v; want %q unchanged", tc.seedPath, got, err, tc.wantStored)
				}
				return
			}
			w, err := LoadEventsWeight(town, "hq")
			if err != nil || !w.CountedAt.Equal(now) || !reflect.DeepEqual(w.Hours[now.Truncate(time.Hour)], tc.wantHours) {
				t.Fatalf("LoadEventsWeight = %+v, %v; want counted_at %v and hours %v", w, err, now, tc.wantHours)
			}
		})
	}
}

// TestExportAllEventsMovesCountedAt: a completed full export moves counted_at with no row inside the last 24h to count; a partial pass leaves the record as it was (gt-nuaj5d).
func TestExportAllEventsMovesCountedAt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 31, 16, 0, 0, 0, time.UTC)
	old := `{"counted_at":"2026-10-31T09:00:00Z","hours":{"2026-10-31T09:00:00Z":{"gt-1":7}}}`
	base := time.Date(2026, 10, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		rowCount int
		partial  bool
	}{
		{"completed full pass moves counted_at", 2, false},
		{"partial pass leaves the record as it was", eventsFullPageRows + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows := make([]eventsTestRow, tc.rowCount)
			for i := range rows {
				rows[i] = eventsTestRow{fmt.Sprintf("00000000-0000-0000-0000-%012d", i), base.Add(time.Duration(i) * time.Second).Format("2006-01-02 15:04:05")}
			}
			d, _ := backupTestDaemon(t)
			d.clock = clockwork.NewFakeClockAt(now)
			town := d.config.TownRoot
			recordPath := filepath.Join(town, ".runtime", "events-weight", "gt.json")
			writeEventsWeight(t, recordPath, old)
			table := (&eventsTableFake{rows: rows}).exporter(t, nil)
			exportTable := func(name string, q beadsql.Query, stage, dataDir string, budget time.Duration) (int, error) {
				n, err := table(name, q, stage, dataDir, budget)
				if err != nil || !tc.partial || name != eventsSizesTable {
					return n, err
				}
				path := filepath.Join(stage, eventsSizesTable+".jsonl")
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("reading the fake size read: %v", err)
				}
				// One row of 1 GiB reaches the cycle byte bound mid-pass.
				mustWrite(t, path, []byte(strings.Replace(string(body), `"value_bytes":0`, `"value_bytes":1073741824`, 1)))
				return n, nil
			}
			_, err := d.exportAllEventsToJsonlWith(osEventsExportOps(), "gt", t.TempDir(), t.TempDir(), time.Minute, exportTable)
			if tc.partial {
				if !errors.Is(err, errEventsExportPartial) {
					t.Fatalf("partial export = %v, want errEventsExportPartial", err)
				}
				if got, readErr := os.ReadFile(recordPath); readErr != nil || string(got) != old {
					t.Fatalf("events weight after a partial pass = %q, %v; want %q unchanged", got, readErr, old)
				}
				return
			}
			w, loadErr := LoadEventsWeight(town, "gt")
			if err != nil || loadErr != nil || !w.CountedAt.Equal(now) || !reflect.DeepEqual(w.Hours, map[time.Time]map[string]int64{time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC): {"gt-1": 7}}) {
				t.Fatalf("export = %v; LoadEventsWeight = %+v, %v; want counted_at %v and hours only the old bucket", err, w, loadErr, now)
			}
		})
	}
}

// TestExportAllEventsCountsNewRows: a completed full events export counts the
// rows newer than both the record's counted_at and the last 24 hours, from the
// end of the export backwards across shards; a missing record counts just the
// last 24 hours; an unreadable shard or row or an unlistable export is logged
// with the database and the export still succeeds (gt-yybw7m).
func TestExportAllEventsCountsNewRows(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 31, 16, 0, 0, 0, time.UTC)
	oldBucket := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	old := `{"counted_at":"2026-10-31T10:00:00Z","hours":{"2026-10-31T10:00:00Z":{"gt-old":7}}}`
	line := func(id, issue, at string) string {
		b, err := json.Marshal(map[string]string{"id": id, "issue_id": issue, "created_at": at})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	skipped := line("e1", "gt-1", "2026-10-31 09:00:00")
	dayOld := line("e4", "gt-4", "2026-10-30 10:00:00")
	mid := line("e2", "gt-2", "2026-10-31 12:00:00")
	newest := line("e3", "gt-3", "2026-10-31 15:00:00")
	counted := map[time.Time]map[string]int64{now.Truncate(time.Hour): {"gt-2": int64(len(mid)), "gt-3": int64(len(newest))}}
	kept := map[time.Time]map[string]int64{oldBucket: {"gt-old": 7}}
	both := map[time.Time]map[string]int64{oldBucket: {"gt-old": 7}, now.Truncate(time.Hour): {"gt-2": int64(len(mid)), "gt-3": int64(len(newest))}}
	for _, tc := range []struct {
		name      string
		record    string
		rows      []string
		split     int
		prepare   func(ops *eventsExportOps, dir string)
		wantLog   []string
		wantHours map[time.Time]map[string]int64
	}{
		{"rows newer than counted_at across two shards", old, []string{skipped, mid, newest}, 2, nil, nil, both},
		{"no record counts just the last 24 hours", "", []string{dayOld, mid, newest}, 0, nil, nil, counted},
		{"an unreadable record counts just the last 24 hours", "{", []string{dayOld, mid, newest}, 0, nil, []string{"gt/events", "replacing the unparsable events weight"}, counted},
		{
			"an unreadable shard is logged and the export succeeds", old, []string{mid, newest}, 1,
			func(ops *eventsExportOps, _ string) {
				ops.readShard = func(path string) ([]string, error) {
					if filepath.Base(path) == "events.2.jsonl" {
						return nil, errors.New("the shard cannot be read")
					}
					return readEventLines(path)
				}
			},
			[]string{"gt/events", "events.2.jsonl", "the shard cannot be read"}, kept,
		},
		{
			"a row that cannot be read is logged and the export succeeds", old, []string{mid}, 0,
			func(ops *eventsExportOps, _ string) {
				ops.readShard = func(string) ([]string, error) { return []string{"not a row"}, nil }
			},
			[]string{"gt/events", "events.jsonl for the events weight"}, kept,
		},
		{
			"an export that cannot be listed is logged and the export succeeds", old, []string{mid}, 0,
			func(ops *eventsExportOps, dir string) {
				rename := ops.rename
				ops.rename = func(oldpath, newpath string) error {
					completed, _ := os.ReadFile(oldpath)
					if err := rename(oldpath, newpath); err != nil || newpath != eventsExportStatePath(dir) || !strings.Contains(string(completed), "full_exported_at\":\"2") {
						return err
					}
					if err := os.RemoveAll(dir); err != nil {
						return err
					}
					return os.WriteFile(dir, nil, 0644)
				}
			},
			[]string{"gt/events", "listing the export for the events weight"}, kept,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := backupTestDaemon(t)
			d.clock = clockwork.NewFakeClockAt(now)
			var logs strings.Builder
			d.logger = log.New(&logs, "", 0)
			if tc.record != "" {
				writeEventsWeight(t, filepath.Join(d.config.TownRoot, ".runtime", "events-weight", "gt.json"), tc.record)
			}
			dir := t.TempDir()
			ops := osEventsExportOps()
			if tc.split > 0 {
				split := false
				ops.verifyShards = func(table string, paths []string, wantRows int, max int64) error {
					if split {
						return verifyShardPaths(table, paths, wantRows, max)
					}
					split = true
					lines, err := readEventLines(paths[0])
					if err != nil {
						return err
					}
					writeEventsShard(t, dir, "events.jsonl", lines[:tc.split]...)
					writeEventsShard(t, dir, "events.2.jsonl", lines[tc.split:]...)
					return verifyShardPaths(table, append(paths, filepath.Join(dir, "events.2.jsonl")), wantRows, max)
				}
			}
			if tc.prepare != nil {
				tc.prepare(&ops, dir)
			}
			n, err := d.exportAllEventsToJsonlWith(ops, "gt", dir, t.TempDir(), time.Minute, withEventColumns((&eventsPageExport{rows: tc.rows}).export))
			if err != nil || n != len(tc.rows) {
				t.Fatalf("exportAllEventsToJsonlWith = %d, %v; want %d rows and no error", n, err, len(tc.rows))
			}
			for _, want := range tc.wantLog {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("logs = %q, want it to name %q", logs.String(), want)
				}
			}
			w, loadErr := LoadEventsWeight(d.config.TownRoot, "gt")
			if loadErr != nil || !w.CountedAt.Equal(now) || !reflect.DeepEqual(w.Hours, tc.wantHours) {
				t.Errorf("LoadEventsWeight = %+v, %v; want counted_at %v and hours %v", w, loadErr, now, tc.wantHours)
			}
		})
	}
}
