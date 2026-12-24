package daemon

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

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
		{"unreadable file is an error", "x", ".runtime", true},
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
}

func TestEventsWeightAdd(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 11, 30, 0, 0, time.UTC)
	hour, old, recent := now.Truncate(time.Hour), now.Add(-25*time.Hour).Truncate(time.Hour), now.Add(-23*time.Hour).Truncate(time.Hour)
	oldSeed := map[time.Time]map[string]int64{old: {"gt-1": 7}, recent: {"gt-2": 3}}
	recentSeed := map[time.Time]map[string]int64{recent: {"gt-2": 3}}
	for _, tc := range []struct {
		name       string
		seed, want map[time.Time]map[string]int64
		lines      []string
		wantErr    bool
	}{
		{"sums line lengths per bead into the hour bucket and drops old buckets", oldSeed, map[time.Time]map[string]int64{recent: {"gt-2": 3}, hour: {"gt-1": 19, "gt-2": 25}}, []string{`{"issue_id":"gt-1"}`, `{"issue_id":"gt-2","n":1}`}, false},
		{"no rows still sets counted_at and drops old buckets", oldSeed, recentSeed, nil, false},
		{"a bad line is an error naming the database and leaves the record", recentSeed, recentSeed, []string{`{"issue_id":"gt-1"}`, "{"}, true},
		{"a line without issue_id is an error naming the database and leaves the record", recentSeed, recentSeed, []string{`{"issue_id":"gt-1"}`, `{"n":1}`}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := &EventsWeight{DB: "gt", Hours: maps.Clone(tc.seed)}
			err := w.Add(now, tc.lines)
			okErr := tc.wantErr == (err != nil) && (err == nil || strings.Contains(err.Error(), "gt"))
			okAt := w.CountedAt.IsZero() == tc.wantErr && (tc.wantErr || w.CountedAt.Equal(now))
			if !okErr || !okAt || !reflect.DeepEqual(w.Hours, tc.want) {
				t.Fatalf("Add(%v) = %v at %v, %v; want %v at %v, wantErr %v naming gt", tc.lines, w.Hours, w.CountedAt, err, tc.want, now, tc.wantErr)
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
}
