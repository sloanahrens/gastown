package daemon

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// TestEventsPageKeyset: the keyset a page's last row yields is its created_at
// and id, and a row the next page cannot be read after is refused (gt-8ffoqv).
func TestEventsPageKeyset(t *testing.T) {
	t.Parallel()
	const (
		id = "6f0c1e3a-0000-4000-8000-000000000001"
		at = "2026-10-31 10:00:00"
	)
	for _, tt := range []struct {
		name          string
		row           string
		wantCreatedAt string
		wantID        string
		wantErr       string
	}{
		{
			name:          "a row carries its created_at and id",
			row:           `{"id":"` + id + `","created_at":"` + at + `"}`,
			wantCreatedAt: at,
			wantID:        id,
		},
		{
			name:    "not json",
			row:     "nope",
			wantErr: "the page's last row",
		},
		{
			name:    "no id",
			row:     `{"created_at":"` + at + `"}`,
			wantErr: "no id",
		},
		{
			name:    "no created_at",
			row:     `{"id":"` + id + `"}`,
			wantErr: "created_at",
		},
		{
			name:    "created_at is not a timestamp",
			row:     `{"id":"` + id + `","created_at":"yesterday"}`,
			wantErr: "created_at",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			createdAt, gotID, err := eventsPageKeyset(json.RawMessage(tt.row))
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("row %s returned keyset %q, %q; want an error", tt.row, createdAt, gotID)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v; want it to name %q", err, tt.wantErr)
				}
				if createdAt != "" || gotID != "" {
					t.Errorf("the refused row returned keyset %q, %q; want empty strings", createdAt, gotID)
				}
				return
			}
			if err != nil {
				t.Fatalf("error = %v", err)
			}
			if createdAt != tt.wantCreatedAt || gotID != tt.wantID {
				t.Errorf("keyset = %q, %q; want %q, %q", createdAt, gotID, tt.wantCreatedAt, tt.wantID)
			}
		})
	}
}

// TestWalkEventsRows: over a tie at the page's end WalkEventsRows returns the first
// limit rows in (created_at, id) order, sends only After and Group, and wraps a read error (gt-9vyt3f).
func TestWalkEventsRows(t *testing.T) {
	t.Parallel()
	const t1, t2 = "2026-10-31 10:00:00", "2026-10-31 10:00:01"
	const id1, id2, id3, id4 = "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222", "33333333-3333-3333-3333-333333333333", "44444444-4444-4444-4444-444444444444"
	rows := []string{eventsLine(id1, t1), eventsLine(id2, t2), eventsLine(id3, t2), eventsLine(id4, t2)}
	for _, tc := range []struct {
		name, afterCreatedAt, afterID string
		limit                         int
		want                          []string
		wantQueries                   []string
	}{
		{"no cursor id", "", "", 3, rows[:3], []string{
			mustInline(t, beadsql.BackupEventsAfterCut("gt", "", 3)),
			mustInline(t, beadsql.BackupEventsGroupCut("gt", t2, "", 2)),
		}},
		{"a cursor id in the tie", t2, id2, 2, rows[2:], []string{mustInline(t, beadsql.BackupEventsGroupCut("gt", t2, id2, 2))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var queries []string
			got, err := WalkEventsRows(eventsReadFake(rows, &queries, 0, nil), "gt", tc.afterCreatedAt, tc.afterID, tc.limit)
			if err != nil {
				t.Fatalf("WalkEventsRows: %v", err)
			}
			if !slices.EqualFunc(got, tc.want, func(row json.RawMessage, line string) bool { return string(row) == line }) {
				t.Errorf("rows = %v, want %q", got, tc.want)
			}
			if !slices.Equal(queries, tc.wantQueries) {
				t.Errorf("statements = %q, want only %q", queries, tc.wantQueries)
			}
		})
	}
	boom := errors.New("the dolt read timed out")
	for _, failAt := range []int{1, 2} {
		var queries []string
		got, err := WalkEventsRows(eventsReadFake(rows, &queries, failAt, boom), "gt", "", "", 3)
		if err == nil || !errors.Is(err, boom) || len(got) != 0 {
			t.Errorf("statement %d failing: rows = %v, err = %v; want no rows and an error wrapping %v", failAt, got, err, boom)
		}
	}
}

// eventsReadFake answers each events statement through matchEventRows, records
// its text, and fails the failAt'th statement with failErr.
func eventsReadFake(rows []string, queries *[]string, failAt int, failErr error) func(beadsql.Query) ([]json.RawMessage, error) {
	return func(q beadsql.Query) ([]json.RawMessage, error) {
		inline, err := q.Inline()
		if err != nil {
			return nil, err
		}
		*queries = append(*queries, inline)
		if len(*queries) == failAt {
			return nil, failErr
		}
		matched, err := matchEventRows(inline, rows)
		if err != nil {
			return nil, err
		}
		out := make([]json.RawMessage, len(matched))
		for i, line := range matched {
			out[i] = json.RawMessage(line)
		}
		return out, nil
	}
}
