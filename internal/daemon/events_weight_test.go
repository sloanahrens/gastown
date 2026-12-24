package daemon

import (
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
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
