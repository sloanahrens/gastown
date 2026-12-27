//go:build integration && !windows

package doltsquash

import (
	"database/sql"
	"fmt"
	"slices"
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

// eventsPageMaxPages bounds the walk well past the seven pages 3000 rows make,
// so a walk that reaches it has stopped moving its cursor.
const eventsPageMaxPages = 10

// TestIntegrationEventsPagesJoinAcrossTies checks export pages across created_at ties join once in order.
func TestIntegrationEventsPagesJoinAcrossTies(t *testing.T) {
	t.Parallel()
	srv := seedEventsPageLab(t)
	var ids []string
	afterAt, afterID, short := "", "", false
	for page := 1; page <= eventsPageMaxPages && !short; page++ {
		statement, err := beadsql.BackupEventsPage("lab", afterAt, afterID, eventsPageSize).Inline()
		if err != nil {
			t.Fatalf("page %d: inlining the page statement: %v", page, err)
		}
		rows, err := srv.db.Query(statement)
		if err != nil {
			t.Fatalf("page %d: querying the page: %v", page, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			rows.Close()
			t.Fatalf("page %d: reading the page columns: %v", page, err)
		}
		idCol, atCol := slices.Index(cols, "id"), slices.Index(cols, "created_at")
		if idCol < 0 || atCol < 0 {
			rows.Close()
			t.Fatalf("page %d: the page has no id or created_at column in %v", page, cols)
		}
		before := len(ids)
		var lastAt, lastID string
		for rows.Next() {
			// Every column is scanned as text: the page returns the whole row, and
			// NULL value columns scan as empty strings.
			vals := make([]sql.NullString, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				t.Fatalf("page %d: scanning a row: %v", page, err)
			}
			id, at := vals[idCol].String, vals[atCol].String
			ids, lastAt, lastID = append(ids, id), at, id
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("page %d: reading the page rows: %v", page, err)
		}
		short = len(ids)-before < eventsPageSize
		afterAt, afterID = lastAt, lastID
	}
	if !short {
		t.Fatalf("the walk reached the %d page bound with no short page", eventsPageMaxPages)
	}
	rows, err := srv.db.Query("SELECT id FROM lab.events ORDER BY created_at, id")
	if err != nil {
		t.Fatalf("querying the reference order: %v", err)
	}
	var want []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatalf("scanning a reference id: %v", err)
		}
		want = append(want, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reading the reference ids: %v", err)
	}
	if len(ids) != eventsPageRows || len(want) != eventsPageRows || !slices.Equal(ids, want) {
		t.Fatalf("the joined pages (%d ids) do not equal the reference order (%d ids)", len(ids), len(want))
	}
}

// TestIntegrationEventsKeysetPlans checks the After statements read events.created_at with no sort and the Group statements use it.
func TestIntegrationEventsKeysetPlans(t *testing.T) {
	t.Parallel()
	srv := seedEventsPageLab(t)
	createdAt, afterID := eventsPageRow(eventsPageRows / 2)
	cases := map[string]struct {
		q      beadsql.Query
		noSort bool
	}{
		"after cut first":    {beadsql.BackupEventsAfterCut("lab", "", eventsPageSize), true},
		"after cut cursor":   {beadsql.BackupEventsAfterCut("lab", createdAt, eventsPageSize), true},
		"after sizes first":  {beadsql.BackupEventsAfterSizes("lab", "", eventsPageSize), true},
		"after sizes cursor": {beadsql.BackupEventsAfterSizes("lab", createdAt, eventsPageSize), true},
		"group cut first":    {beadsql.BackupEventsGroupCut("lab", createdAt, "", eventsPageSize), false},
		"group cut id":       {beadsql.BackupEventsGroupCut("lab", createdAt, afterID, eventsPageSize), false},
		"group sizes first":  {beadsql.BackupEventsGroupSizes("lab", createdAt, "", eventsPageSize), false},
		"group sizes id":     {beadsql.BackupEventsGroupSizes("lab", createdAt, afterID, eventsPageSize), false},
	}
	for name, tc := range cases {
		statement, err := tc.q.Inline()
		if err != nil {
			t.Fatalf("inlining %s: %v", name, err)
		}
		rows, err := srv.db.Query("EXPLAIN PLAN " + statement)
		if err != nil {
			t.Fatalf("explaining %s: %v", name, err)
		}
		var plan []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				t.Fatalf("scanning %s plan: %v", name, err)
			}
			plan = append(plan, line)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("reading %s plan: %v", name, err)
		}
		text := strings.Join(plan, "\n")
		if !strings.Contains(text, "events.created_at") {
			t.Errorf("%s plan does not use events.created_at:\n%s", name, text)
		}
		if tc.noSort && (!strings.Contains(text, "IndexedTableAccess") || strings.Contains(text, "TopN") || strings.Contains(text, "Sort(")) {
			t.Errorf("%s plan sorts or lacks IndexedTableAccess on events.created_at:\n%s", name, text)
		}
	}
}
