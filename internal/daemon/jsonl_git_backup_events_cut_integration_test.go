//go:build integration

package daemon

import (
	"bytes"
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/testutil"
)

// TestIntegrationEventsCutExportMatchesUncut: on real Dolt a page holding a
// value over the backup cap, one under it and NULLs exports the same bytes
// through BackupEventsAfterCut as through BackupEventsPage. The three seeded
// rows have different created_at values, so both statements return them in the
// same order.
func TestIntegrationEventsCutExportMatchesUncut(t *testing.T) {
	t.Parallel()
	testutil.RequireDoltContainer(t)
	port := testutil.DoltContainerPort()
	town := t.TempDir()
	writeManagedDoltConfig(t, town, "listener:\n  port: "+port+"\n")
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0)}
	target := d.resolveJsonlTarget()
	if !target.useServer {
		t.Fatal("the Dolt endpoint is not in server mode")
	}
	dbName := createTestDB(t)
	conn, err := openTestDoltDB(d, dbName)
	if err != nil {
		t.Fatalf("connect to %s: %v", dbName, err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), testDoltSQLTimeout)
	defer cancel()
	if _, err := conn.ExecContext(ctx, "CREATE TABLE events (id VARCHAR(36) PRIMARY KEY, issue_id VARCHAR(255), event_type VARCHAR(255), actor VARCHAR(255), created_at DATETIME, comment TEXT, old_value TEXT, new_value TEXT)"); err != nil {
		t.Fatalf("creating the events table: %v", err)
	}
	long := strings.Repeat("n", eventValueBackupCap+1000)
	for _, row := range []struct {
		id, createdAt               string
		comment, oldValue, newValue any
	}{
		{"11111111-1111-1111-1111-111111111111", "2026-12-25 02:00:00", "long", long, "short"},
		{"22222222-2222-2222-2222-222222222222", "2026-12-25 02:00:01", "under", "under", "small"},
		{"33333333-3333-3333-3333-333333333333", "2026-12-25 02:00:02", nil, nil, nil},
	} {
		if _, err := conn.ExecContext(ctx,
			"INSERT INTO events (id, issue_id, event_type, actor, created_at, comment, old_value, new_value) VALUES (?, 'gt', 'updated', 'test', ?, ?, ?, ?)",
			row.id, row.createdAt, row.comment, row.oldValue, row.newValue); err != nil {
			t.Fatalf("inserting events row %s: %v", row.id, err)
		}
	}
	if _, err := conn.ExecContext(ctx, "CALL DOLT_COMMIT('-Am', 'events cut export test')"); err != nil {
		t.Fatalf("committing the events rows: %v", err)
	}
	dataDir := filepath.Join(town, ".dolt-data")
	exportBytes := func(name string, q beadsql.Query) []byte {
		t.Helper()
		dir := t.TempDir()
		if _, err := d.exportTableToJsonl(target, "events", q, dir, dataDir, time.Minute); err != nil {
			t.Fatalf("%s export: %v", name, err)
		}
		paths, err := jsonlShardPaths(dir, "events")
		if err != nil {
			t.Fatalf("%s export shards: %v", name, err)
		}
		var out []byte
		for _, path := range paths {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%s export reading %s: %v", name, filepath.Base(path), err)
			}
			out = append(out, data...)
		}
		return out
	}
	uncut := exportBytes("uncut", beadsql.BackupEventsPage(dbName, "", "", 10))
	cut := exportBytes("cut", beadsql.BackupEventsAfterCut(dbName, "", 10))
	if !bytes.Contains(uncut, []byte("...[truncated")) {
		t.Error("the uncut export holds no truncated value: the over-cap row was not capped")
	}
	if !bytes.Equal(uncut, cut) {
		t.Errorf("the cut export (%d bytes) differs from the uncut export (%d bytes)", len(cut), len(uncut))
	}
}
