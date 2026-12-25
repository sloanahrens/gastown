package daemon

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const eventsEndLastAt, eventsEndLastID = "2026-10-31 10:00:02", "e3"

// eventsEndPage is a readPage that returns rows whatever keyset it is given.
func eventsEndPage(rows ...json.RawMessage) func(string, string, int) ([]json.RawMessage, error) {
	return func(string, string, int) ([]json.RawMessage, error) { return rows, nil }
}

// TestGuardEventsEndEmptyBeforeLastKeyRefuses: a short page whose key is before
// the last row is an error naming the events table, the page's rows and both keys (gt-39a77p).
func TestGuardEventsEndEmptyBeforeLastKeyRefuses(t *testing.T) {
	t.Parallel()
	row2 := json.RawMessage(`{"id":"e2","created_at":"2026-10-31 10:00:01"}`)
	for _, tt := range []struct {
		name           string
		page           func(string, string, int) ([]json.RawMessage, error)
		afterCreatedAt string
		afterID        string
		want           []string
	}{
		{"an empty page after a row before the last", eventsEndPage(), "2026-10-31 10:00:01", "e2", []string{"0-row", "2026-10-31 10:00:01", "e2"}},
		{"a one-row page before the last", eventsEndPage(row2), "2026-10-31 10:00:00", "e1", []string{"1-row", "2026-10-31 10:00:01", "e2"}},
		{"an empty page from the start", eventsEndPage(), "", "", []string{"0-row"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := guardEventsEnd(tt.page, eventsEndLastAt, eventsEndLastID)(tt.afterCreatedAt, tt.afterID, 3)
			if err == nil {
				t.Fatal("a short page before the last row was not refused")
			}
			for _, want := range append([]string{"events table", eventsEndLastAt, eventsEndLastID}, tt.want...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v; want it to name %q", err, want)
				}
			}
		})
	}
}

// TestGuardEventsEndAtLastKeyEnds: at or past the last row a short or empty page
// ends the read, and so do a full page and an empty last key (gt-39a77p).
func TestGuardEventsEndAtLastKeyEnds(t *testing.T) {
	t.Parallel()
	row1 := json.RawMessage(`{"id":"e1","created_at":"2026-10-31 10:00:00"}`)
	row3 := json.RawMessage(`{"id":"e3","created_at":"2026-10-31 10:00:02"}`)
	row4 := json.RawMessage(`{"id":"e4","created_at":"2026-10-31 10:00:03"}`)
	for _, tt := range []struct {
		name           string
		page           func(string, string, int) ([]json.RawMessage, error)
		limit          int
		afterCreatedAt string
		afterID        string
		lastCreatedAt  string
		lastID         string
		wantRows       int
	}{
		{"an empty page at the last row", eventsEndPage(), 3, eventsEndLastAt, eventsEndLastID, eventsEndLastAt, eventsEndLastID, 0},
		{"an empty page past the last row", eventsEndPage(), 3, "2026-10-31 10:00:03", "e4", eventsEndLastAt, eventsEndLastID, 0},
		{"a short page ending at the last row", eventsEndPage(row3), 3, "2026-10-31 10:00:01", "e2", eventsEndLastAt, eventsEndLastID, 1},
		{"a short page ending past the last row", eventsEndPage(row4), 3, eventsEndLastAt, eventsEndLastID, eventsEndLastAt, eventsEndLastID, 1},
		{"a full page before the last row", eventsEndPage(row1), 1, "", "", eventsEndLastAt, eventsEndLastID, 1},
		{"an empty last key", eventsEndPage(), 3, "", "", "", "", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rows, err := guardEventsEnd(tt.page, tt.lastCreatedAt, tt.lastID)(tt.afterCreatedAt, tt.afterID, tt.limit)
			if err != nil || len(rows) != tt.wantRows {
				t.Errorf("rows = %d, error = %v; want the %d rows passed through", len(rows), err, tt.wantRows)
			}
		})
	}
}

// TestGuardEventsEndReadErrors: an inner read error comes back unchanged, and a
// short page whose last row has no readable key is an error naming the events
// table (gt-39a77p).
func TestGuardEventsEndReadErrors(t *testing.T) {
	t.Parallel()
	boom := errors.New("the read failed")
	read := guardEventsEnd(func(string, string, int) ([]json.RawMessage, error) { return nil, boom }, eventsEndLastAt, eventsEndLastID)
	if _, err := read("", "", 3); !errors.Is(err, boom) {
		t.Errorf("error = %v; want the read's error unchanged", err)
	}
	unreadable := guardEventsEnd(eventsEndPage(json.RawMessage("nope")), eventsEndLastAt, eventsEndLastID)
	if _, err := unreadable("", "", 3); err == nil || !strings.Contains(err.Error(), "the events table") {
		t.Errorf("error = %v; want an unreadable last row named as the events table", err)
	}
}
