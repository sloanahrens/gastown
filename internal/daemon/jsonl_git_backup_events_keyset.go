package daemon

import (
	"encoding/json"
	"fmt"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// eventsPageKeyset reads a page's keyset from its last row: the created_at and
// id BackupEventsPage starts the next page after. A row that is not an exported
// events row is refused rather than read as an empty keyset, which would restart
// the paged read at the first row.
func eventsPageKeyset(row json.RawMessage) (createdAt, id string, err error) {
	parsed, err := parseEventRow(string(row))
	if err != nil {
		return "", "", fmt.Errorf("the page's last row: %w", err)
	}
	return parsed.createdAt, parsed.id, nil
}

// WalkEventsRows returns the first limit events rows after the (createdAt, afterID)
// cursor in (created_at, id) order, wrapping any error from read with no rows.
func WalkEventsRows(read func(beadsql.Query) ([]json.RawMessage, error), db, createdAt, afterID string, limit int) ([]json.RawMessage, error) {
	after := func(createdAt string, limit int) ([]json.RawMessage, error) {
		return read(beadsql.BackupEventsAfterCut(db, createdAt, limit))
	}
	group := func(createdAt, id string, limit int) ([]json.RawMessage, error) {
		return read(beadsql.BackupEventsGroupCut(db, createdAt, id, limit))
	}
	rows, err := beadsql.WalkEventsAfter(after, group, createdAt, afterID, limit, eventsPageKeyset)
	if err != nil {
		return nil, fmt.Errorf("walk events rows: %w", err)
	}
	return rows, nil
}
