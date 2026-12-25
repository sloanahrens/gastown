//go:build integration

package daemon

import (
	"context"
	"io"
	"log"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/testutil"
)

// TestIntegrationEventsPageSizesReadsRealDolt reads page sizes through the real
// Dolt client in server mode: the text row sums its columns and the all-NULL
// row is 0.
func TestIntegrationEventsPageSizesReadsRealDolt(t *testing.T) {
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
	for _, q := range []string{
		"CREATE TABLE events (id VARCHAR(36) PRIMARY KEY, created_at DATETIME, old_value TEXT, new_value TEXT, comment TEXT)",
		"INSERT INTO events VALUES ('11111111-1111-1111-1111-111111111111', '2026-12-25 02:00:00', 'abc', 'de', 'f'), ('22222222-2222-2222-2222-222222222222', '2026-12-25 02:00:01', NULL, NULL, NULL)",
		"CALL DOLT_COMMIT('-Am', 'events sizes test')",
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	export := func(table string, q beadsql.Query, dir, dataDir string, budget time.Duration) (int, error) {
		return d.exportTableToJsonl(target, table, q, dir, dataDir, budget)
	}
	sizes, err := d.eventsPageSizesReader(dbName, filepath.Join(town, ".dolt-data"), time.Minute, export)("", "", 10)
	if err != nil {
		t.Fatalf("read events page sizes: %v", err)
	}
	if want := []int64{6, 0}; !slices.Equal(sizes, want) {
		t.Errorf("sizes = %v, want %v", sizes, want)
	}
}
