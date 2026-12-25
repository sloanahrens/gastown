package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
)

func fsOf(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for name, body := range files {
		m[name] = &fstest.MapFile{Data: []byte(body)}
	}
	return m
}

func TestLoadMigrationsOrdersAndNames(t *testing.T) {
	t.Parallel() // unit tier: pure parsing over an in-memory filesystem
	got, err := loadMigrations(fsOf(map[string]string{
		"schema/0002_labels.sql": "-- two",
		"schema/0001_core.sql":   "-- one",
	}), "schema")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].version != 1 || got[0].name != "core" || got[1].version != 2 || got[1].name != "labels" {
		t.Fatalf("loadMigrations = %+v, want versions 1 core, 2 labels in order", got)
	}
	if got[0].sql != "-- one" {
		t.Errorf("migration 1 sql = %q, want its file's text", got[0].sql)
	}
}

func TestLoadMigrationsRejectsBadSets(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"gap":          {map[string]string{"schema/0001_a.sql": "x", "schema/0003_c.sql": "x"}, "0002"},
		"starts at 2":  {map[string]string{"schema/0002_a.sql": "x"}, "0001"},
		"bad name":     {map[string]string{"schema/0001_a.sql": "x", "schema/core.sql": "x"}, "core.sql"},
		"upper case":   {map[string]string{"schema/0001_Core.sql": "x"}, "0001_Core.sql"},
		"duplicate":    {map[string]string{"schema/0001_a.sql": "x", "schema/0001_b.sql": "x"}, "0001"},
		"none":         {map[string]string{"schema/readme.txt": "x"}, "no migrations"},
		"empty sql":    {map[string]string{"schema/0001_a.sql": "  \n"}, "empty"},
		"non-sql file": {map[string]string{"schema/0001_a.sql": "x", "schema/0002_b.txt": "x"}, "0002_b.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMigrations(fsOf(tc.files), "schema")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("loadMigrations error = %v, want one naming %q", err, tc.want)
			}
		})
	}
}

// The binary's own migrations must load: a bad file name or a gap is caught
// here, in the unit tier, not when a database is first opened.
func TestEmbeddedMigrationsLoad(t *testing.T) {
	t.Parallel()
	ms, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) == 0 || SchemaLevel() != len(ms) {
		t.Errorf("SchemaLevel() = %d with %d migrations, want them equal and at least 1", SchemaLevel(), len(ms))
	}
}

var twoMigrations = []migration{{version: 1, name: "core"}, {version: 2, name: "labels"}}

// marked builds a migration set from each version's additive flag, oldest first.
func marked(additive ...bool) []migration {
	var ms []migration
	for i, a := range additive {
		ms = append(ms, migration{version: i + 1, name: "m", additive: a})
	}
	return ms
}

// A client at the floor reads every version above it, all additive; one below
// the newest non-additive version does not.
func TestMinClientLevelIsTheNewestNonAdditiveVersion(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ms   []migration
		want int
	}{
		"none marked":   {marked(false, false, false), 3},
		"newest marked": {marked(false, false, true), 2},
		"middle marked": {marked(false, true, true), 1},
		"all marked":    {marked(true, true), 1},
		"single marked": {marked(true), 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := minClientLevelOf(tc.ms); got != tc.want {
				t.Errorf("minClientLevelOf = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestMinClientLevelWithinTheEmbeddedSet(t *testing.T) {
	t.Parallel()
	if got := MinClientLevel(); got < 1 || got > SchemaLevel() {
		t.Errorf("MinClientLevel() = %d, want between 1 and SchemaLevel() = %d", got, SchemaLevel())
	}
}

// TestRevisionMigrationKeepsLevelFiveClients: the revision migration is
// additive, so the binary is at level 6 and still serves level-5 clients, and
// a level-5 binary serves the level-6 database.
func TestRevisionMigrationKeepsLevelFiveClients(t *testing.T) {
	t.Parallel()
	if got := SchemaLevel(); got != 6 {
		t.Errorf("SchemaLevel() = %d, want 6", got)
	}
	if got := MinClientLevel(); got != 5 {
		t.Errorf("MinClientLevel() = %d, want 5", got)
	}
}

func TestCheckHistory(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		applied map[int]string
		max     int
		want    string // "" means no error
	}{
		"fresh database":       {map[int]string{}, 0, ""},
		"partly migrated":      {map[int]string{1: "core"}, 1, ""},
		"fully migrated":       {map[int]string{1: "core", 2: "labels"}, 2, ""},
		"newer than binary":    {map[int]string{1: "core", 2: "labels", 3: "future"}, 3, "newer"},
		"gap below the newest": {map[int]string{2: "labels"}, 2, "gap"},
		"renamed version":      {map[int]string{1: "other"}, 1, "version 1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := checkHistory(twoMigrations, tc.applied, tc.max)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("checkHistory = %v, want nil", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("checkHistory = %v, want an error mentioning %q", err, tc.want)
			}
		})
	}
}

// A binary whose embedded migrations do not load must not report a schema
// level of 0, which reads as "no schema yet".
func TestLevelOfPanicsOnABrokenSet(t *testing.T) {
	t.Parallel()
	if got := levelOf(twoMigrations, nil); got != 2 {
		t.Errorf("levelOf = %d, want 2", got)
	}
	defer func() {
		if recover() == nil {
			t.Error("levelOf with a load error did not panic")
		}
	}()
	levelOf(nil, errors.New("boom"))
}

// The mark is the first line exactly, read through the loadMigrations call that sets it.
func TestMigrationAdditiveMarker(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]bool{
		"-- additive\nALTER TABLE x;":            true,
		"-- additive \r\nALTER TABLE x;":         true,
		"-- header\n-- additive\nALTER TABLE x;": false,
		"-- additive: widens\nALTER TABLE x;":    false,
		"-- Additive\nALTER TABLE x;":            false,
	} {
		got, err := loadMigrations(fsOf(map[string]string{"schema/0001_a.sql": body}), "schema")
		if err != nil {
			t.Fatal(err)
		}
		if got[0].additive != want {
			t.Errorf("marker in %q: additive = %v, want %v", body, got[0].additive, want)
		}
	}
}

// fakeQuerier is the pool and the row it returns, so a failed count can be driven.
type fakeQuerier struct {
	n   int
	err error
}

func (q fakeQuerier) QueryRow(context.Context, string, ...any) pgx.Row { return q }

func (q fakeQuerier) Scan(dest ...any) error {
	*dest[0].(*int) = q.n
	return q.err
}

func TestMigrationNonAdditiveAbove(t *testing.T) {
	t.Parallel()
	n, err := NonAdditiveAbove(context.Background(), fakeQuerier{n: 2}, 5)
	if err != nil || n != 2 {
		t.Errorf("NonAdditiveAbove = %d, %v; want 2, nil", n, err)
	}
	if _, err := NonAdditiveAbove(context.Background(), fakeQuerier{err: errors.New("undefined column")}, 5); err == nil {
		t.Error("a failed count returned no error")
	}
}
