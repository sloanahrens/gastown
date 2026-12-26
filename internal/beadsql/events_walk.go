package beadsql

import (
	"fmt"
	"sort"
)

// walkRow pairs a row with its key, read once so a key error leaves no row
// returned.
type walkRow[T any] struct {
	row T
	at  string
	id  string
}

// WalkEventsAfterTime returns the first limit events rows after createdAt in
// (created_at, id) order.
//
// The engine promises no order inside a tie for ORDER BY created_at, so no row
// of a partly read group is kept from that read: a full page's last timestamp L
// is re-read whole through group and its rows stamped L are dropped. An error
// from after, group or key is returned with no rows, as is a limit that is not
// positive.
func WalkEventsAfterTime[T any](after func(createdAt string, limit int) ([]T, error), group func(createdAt, afterID string, limit int) ([]T, error), createdAt string, limit int, key func(T) (createdAt, id string, err error)) ([]T, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("beadsql: walk events limit %d is not positive", limit)
	}
	page, err := after(createdAt, limit)
	if err != nil {
		return nil, fmt.Errorf("beadsql: walk events after %s: %w", createdAt, err)
	}
	rows := make([]walkRow[T], len(page))
	for i, row := range page {
		at, id, err := key(row)
		if err != nil {
			return nil, fmt.Errorf("beadsql: walk events key: %w", err)
		}
		rows[i] = walkRow[T]{row, at, id}
	}
	var tail []T
	if len(rows) < limit {
		sortWalkRows(rows)
	} else {
		last := rows[len(rows)-1].at
		kept := rows[:0]
		for _, r := range rows {
			if r.at != last {
				kept = append(kept, r)
			}
		}
		rows = kept
		sortWalkRows(rows)
		tail, err = group(last, "", limit-len(rows))
		if err != nil {
			return nil, fmt.Errorf("beadsql: walk events group %s: %w", last, err)
		}
	}
	out := make([]T, 0, len(rows)+len(tail))
	for _, r := range rows {
		out = append(out, r.row)
	}
	return append(out, tail...), nil
}

// WalkEventsAfter returns the first limit events rows after the (createdAt, id)
// cursor in (created_at, id) order. An error from any read is returned with no
// rows, as is a limit that is not positive.
func WalkEventsAfter[T any](after func(createdAt string, limit int) ([]T, error), group func(createdAt, afterID string, limit int) ([]T, error), createdAt, id string, limit int, key func(T) (createdAt, id string, err error)) ([]T, error) {
	if id == "" {
		return WalkEventsAfterTime(after, group, createdAt, limit, key)
	}
	if limit <= 0 {
		return nil, fmt.Errorf("beadsql: walk events limit %d is not positive", limit)
	}
	g, err := group(createdAt, id, limit)
	if err != nil {
		return nil, fmt.Errorf("beadsql: walk events group %s after %s: %w", createdAt, id, err)
	}
	if len(g) == limit {
		return g, nil
	}
	rest, err := WalkEventsAfterTime(after, group, createdAt, limit-len(g), key)
	if err != nil {
		return nil, err
	}
	return append(g, rest...), nil
}

// sortWalkRows orders rows by (created_at, id). created_at compares lexically
// because the server renders a DATETIME at one fixed width.
func sortWalkRows[T any](rows []walkRow[T]) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].at != rows[j].at {
			return rows[i].at < rows[j].at
		}
		return rows[i].id < rows[j].id
	})
}
