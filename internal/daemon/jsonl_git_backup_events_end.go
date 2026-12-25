package daemon

import (
	"encoding/json"
	"fmt"
)

// guardEventsEnd wraps readPage so a short page ends the paged read only at the
// events table's last row (lastCreatedAt, lastID). A key before that row is
// refused: a wrong cursor or a filtered read would end the export short with no
// error. An empty lastCreatedAt and lastID mean the table was empty when asked.
func guardEventsEnd(readPage func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error), lastCreatedAt, lastID string) func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error) {
	return func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error) {
		rows, err := readPage(afterCreatedAt, afterID, limit)
		if err != nil || len(rows) >= limit || (lastCreatedAt == "" && lastID == "") {
			return rows, err
		}
		createdAt, id := afterCreatedAt, afterID
		if len(rows) > 0 {
			if createdAt, id, err = eventsPageKeyset(rows[len(rows)-1]); err != nil {
				return nil, fmt.Errorf("the events table: %w", err)
			}
		}
		if eventsRowLess(eventsRow{createdAt: createdAt, id: id}, eventsRow{createdAt: lastCreatedAt, id: lastID}) {
			return nil, fmt.Errorf("the events table: a %d-row page ends at (%q, %q), before its last row (%q, %q)", len(rows), createdAt, id, lastCreatedAt, lastID)
		}
		return rows, nil
	}
}
