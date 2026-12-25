package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// eventsCutColumns are the events table columns the backup's cut statements
// name. A column outside them is left out of the offsite copy with no error.
var eventsCutColumns = []string{"actor", "comment", "created_at", "event_type", "id", "issue_id", "new_value", "old_value"}

// eventsColumnsGuard reads db's events table columns through exportTable as
// "event_columns", staged under eventsIncomingDir and removed after. It refuses
// a column eventsCutColumns does not name, a cut column the table lacks, and a
// read with no columns, a failed read or a row without a name. Each error names db.
func (d *Daemon) eventsColumnsGuard(db, dataDir string, budget time.Duration, exportTable jsonlTableExporter) error {
	if !validDBName.MatchString(db) {
		return fmt.Errorf("events columns: invalid database name %q", db)
	}
	if budget <= 0 {
		return fmt.Errorf("%s: the column read of the events table has no budget left", db)
	}
	repo, _ := JsonlBackupRepo(d.config.TownRoot, d.patrol())
	stage := filepath.Join(repo, db, eventsIncomingDir, "columns")
	if err := os.MkdirAll(stage, 0755); err != nil {
		return fmt.Errorf("%s: creating the events columns stage: %w", db, err)
	}
	defer func() { _ = os.RemoveAll(stage) }()
	n, err := exportTable("event_columns", beadsql.BackupEventsColumns(db), stage, dataDir, budget)
	if err != nil {
		return fmt.Errorf("%s: reading the columns of the events table: %w", db, err)
	}
	paths, err := jsonlShardPaths(stage, "event_columns")
	if err != nil {
		return fmt.Errorf("%s: reading the columns of the events table: %w", db, err)
	}
	var lines []string
	for _, path := range paths {
		got, err := readEventLines(path)
		if err != nil {
			return fmt.Errorf("%s: reading the columns of the events table: %w", db, err)
		}
		lines = append(lines, got...)
	}
	if n != len(lines) || len(lines) == 0 {
		return fmt.Errorf("%s: the column read of the events table reported %d rows and staged %d", db, n, len(lines))
	}
	seen := make(map[string]bool, len(lines))
	var extra []string
	for _, line := range lines {
		var row struct {
			Name *string `json:"name"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil || row.Name == nil {
			return fmt.Errorf("%s: a column row is not JSON with a name", db)
		}
		seen[*row.Name] = true
		if !slices.Contains(eventsCutColumns, *row.Name) {
			extra = append(extra, *row.Name)
		}
	}
	var missing []string
	for _, name := range eventsCutColumns {
		if !seen[name] {
			missing = append(missing, name)
		}
	}
	if len(extra) > 0 || len(missing) > 0 {
		return fmt.Errorf("%s: the events table's columns are not the cut's: not named by the cut %v, missing from the table %v", db, extra, missing)
	}
	return nil
}
