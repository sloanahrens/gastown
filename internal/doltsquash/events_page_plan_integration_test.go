//go:build integration && !windows

package doltsquash

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// eventsPageTable is the bead store's events schema without its foreign key to issues.
const eventsPageTable = "CREATE TABLE events (issue_id VARCHAR(255) NOT NULL, event_type VARCHAR(32) NOT NULL, actor VARCHAR(255) NOT NULL, old_value LONGTEXT, new_value LONGTEXT, comment TEXT, created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, id CHAR(36) NOT NULL, PRIMARY KEY (id), INDEX idx_events_created_at (created_at), INDEX idx_events_issue (issue_id))"

const eventsPageRows, eventsPageBatch, eventsPageTie, eventsPageSize = 3000, 500, 7, 500

// eventsPageRow returns row i's created_at and UUID-shaped id: eventsPageTie rows
// share a created_at, and the hash makes the id order differ from the insert order.
func eventsPageRow(i int) (string, string) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := base.Add(time.Duration(i/eventsPageTie) * time.Second).Format("2006-01-02 15:04:05")
	return at, fmt.Sprintf("%08x-0000-4000-8000-%012d", uint32(i)*2654435761, i)
}

// seedEventsPageLab starts the lab server, creates the events table and inserts
// eventsPageRows rows, naming the failed step (server via the lab start helpers).
func seedEventsPageLab(t *testing.T) *labServer {
	t.Helper()
	requireLabDolt(t)
	srv := startLabServer(t)
	if _, err := srv.db.Exec(eventsPageTable); err != nil {
		t.Fatalf("creating the events table: %v", err)
	}
	for start := 0; start < eventsPageRows; start += eventsPageBatch {
		end := min(start+eventsPageBatch, eventsPageRows)
		values := make([]string, 0, end-start)
		for i := start; i < end; i++ {
			at, id := eventsPageRow(i)
			values = append(values, fmt.Sprintf("('gt-%04d', 'status', 'lab', '%s', '%s')", i, at, id))
		}
		if _, err := srv.db.Exec("INSERT INTO events (issue_id, event_type, actor, created_at, id) VALUES " + strings.Join(values, ", ")); err != nil {
			t.Fatalf("inserting events rows %d to %d: %v", start, end-1, err)
		}
	}
	return srv
}

// TestIntegrationEventsPagePlanSeeks checks the cut and sizes pages after a row seek idx_events_created_at.
func TestIntegrationEventsPagePlanSeeks(t *testing.T) {
	t.Parallel()
	srv := seedEventsPageLab(t)
	afterAt, afterID := eventsPageRow(eventsPageRows / 2)
	for name, q := range map[string]beadsql.Query{
		"cut":   beadsql.BackupEventsPageCut("lab", afterAt, afterID, eventsPageSize),
		"sizes": beadsql.BackupEventsPageSizes("lab", afterAt, afterID, eventsPageSize),
	} {
		statement, err := q.Inline()
		if err != nil {
			t.Fatalf("inlining the %s page statement: %v", name, err)
		}
		rows, err := srv.db.Query("EXPLAIN " + statement)
		if err != nil {
			t.Fatalf("explaining the %s page: %v", name, err)
		}
		var plan []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				t.Fatalf("scanning the %s page plan: %v", name, err)
			}
			plan = append(plan, line)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("reading the %s page plan: %v", name, err)
		}
		text := strings.Join(plan, "\n")
		if !strings.Contains(text, "IndexedTableAccess") || !strings.Contains(text, "events.created_at") {
			t.Errorf("the %s page plan does not show IndexedTableAccess on events.created_at:\n%s", name, text)
		}
	}
}
