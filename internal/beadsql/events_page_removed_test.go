package beadsql

import (
	"errors"
	"testing"
)

// TestExportPageStatementsRemoved: InCatalog refuses the old cut and sizes page
// statements now that the export reads through the keyset walk.
func TestExportPageStatementsRemoved(t *testing.T) {
	t.Parallel()
	for _, stmt := range []string{
		"SELECT id, issue_id, event_type, actor, created_at, comment, LEFT(old_value, 8193) AS old_value, IF(LENGTH(old_value) > 8192, LENGTH(old_value), NULL) AS old_value_bytes, LEFT(new_value, 8193) AS new_value, IF(LENGTH(new_value) > 8192, LENGTH(new_value), NULL) AS new_value_bytes FROM `hq`.events ORDER BY created_at, id LIMIT 100",
		"SELECT id, created_at, COALESCE(LENGTH(old_value),0) + COALESCE(LENGTH(new_value),0) + COALESCE(LENGTH(comment),0) AS value_bytes FROM `hq`.events ORDER BY created_at, id LIMIT 100",
	} {
		if err := InCatalog(stmt); !errors.Is(err, ErrNotInCatalog) {
			t.Errorf("InCatalog(%q) = %v; want ErrNotInCatalog", stmt, err)
		}
	}
}
