package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// eventsColumnsFile stages body as the column read's shard and reports n rows.
func eventsColumnsFile(n int, body string) jsonlTableExporter {
	return func(_ string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
		return n, os.WriteFile(filepath.Join(dir, "event_columns.jsonl"), []byte(body), 0644)
	}
}

// eventsColumnsExport stages one {"name": ...} row per column, as the exporter does.
func eventsColumnsExport(names ...string) jsonlTableExporter {
	var b strings.Builder
	for _, name := range names {
		fmt.Fprintf(&b, "{\"name\":%q}\n", name)
	}
	return eventsColumnsFile(len(names), b.String())
}

// TestEventsColumnsGuard: the eight cut columns pass. Every other read is
// refused with an error naming the database, and the stage is removed after.
func TestEventsColumnsGuard(t *testing.T) {
	t.Parallel()
	known := []string{"old_value", "id", "issue_id", "event_type", "actor", "created_at", "comment", "new_value"}
	failed := func(string, beadsql.Query, string, string, time.Duration) (int, error) { return 0, errors.New("boom") }
	removed := func(_ string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
		return 1, os.RemoveAll(dir)
	}
	dirShard := func(_ string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
		return 1, os.Mkdir(filepath.Join(dir, "event_columns.jsonl"), 0755)
	}
	for _, tc := range []struct {
		name     string
		db       string
		noBudget bool
		block    bool // a file where the database's repo directory belongs
		export   jsonlTableExporter
		wantErr  string // empty: the guard passes
	}{
		{name: "the eight cut columns", export: eventsColumnsExport(known...)},
		{name: "an extra column", export: eventsColumnsExport(append(known, "tenant")...), wantErr: "gt: the events table's columns are not the cut's: not named by the cut [tenant]"},
		{name: "a missing column", export: eventsColumnsExport("old_value", "id", "issue_id", "event_type", "actor", "created_at", "new_value"), wantErr: "gt: the events table's columns are not the cut's: not named by the cut [], missing from the table [comment]"},
		{name: "no rows", export: eventsColumnsExport(), wantErr: "gt: the column read of the events table reported 0 rows and staged 0"},
		{name: "a failed read", export: failed, wantErr: "gt: reading the columns of the events table: boom"},
		{name: "a row reported and none written", export: eventsColumnsFile(1, ""), wantErr: "gt: the column read of the events table reported 1 rows and staged 0"},
		{name: "a line that is not JSON", export: eventsColumnsFile(1, "not json\n"), wantErr: "gt: a column row is not JSON with a name"},
		{name: "a row with no name", export: eventsColumnsFile(1, "{}\n"), wantErr: "gt: a column row is not JSON with a name"},
		{name: "a staged row that cannot be read", export: dirShard, wantErr: "gt: reading the columns of the events table"},
		{name: "a stage that cannot be listed", export: removed, wantErr: "gt: reading the columns of the events table"},
		{name: "a stage that cannot be created", block: true, wantErr: "gt: creating the events columns stage"},
		{name: "no budget left", noBudget: true, wantErr: "gt: the column read of the events table has no budget left"},
		{name: "an invalid database name", db: "bad;name", wantErr: `invalid database name "bad;name"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, budget := "gt", time.Minute
			if tc.db != "" {
				db = tc.db
			}
			if tc.noBudget {
				budget = 0
			}
			town := t.TempDir()
			repo, _ := JsonlBackupRepo(town, nil)
			if tc.block {
				if err := os.MkdirAll(repo, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(repo, db), []byte("in the way"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			d := &Daemon{config: &Config{TownRoot: town}}
			err := d.eventsColumnsGuard(db, "/data", budget, tc.export)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Errorf("error = %v, want none", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Errorf("error = %v, want one containing %q", err, tc.wantErr)
			}
			if !tc.block {
				if _, statErr := os.Stat(filepath.Join(repo, db, eventsIncomingDir, "columns")); !os.IsNotExist(statErr) {
					t.Errorf("the columns stage was not removed: %v", statErr)
				}
			}
		})
	}
}
