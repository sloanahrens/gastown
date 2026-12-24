package daemon

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestEventsArchivePages(t *testing.T) {
	t.Parallel()
	const older, ts = "2026-12-24 09:59:59", "2026-12-24 10:00:00"
	all := make([][]string, 405)
	for i := range all {
		at := ts
		if i == 0 {
			at = older
		}
		all[i] = []string{fmt.Sprintf("%08d-0000-0000-0000-000000000000", i+1), at}
	}
	archived := map[string]bool{all[2][0]: true, all[202][0]: true}
	boom := errors.New("page read failed")
	tests := []struct {
		name      string
		since     string
		limit     int
		wantCalls int
		firstID   string
		failAt    int
		columns   []string
		errText   string
	}{
		{"all pages stop on the short page", ts, 1000, 3, eventsArchiveFirstID, 0, nil, ""},
		{"bound stops inside the first page", ts, 120, 1, eventsArchiveFirstID, 0, nil, ""},
		{"bound stops inside the second page", ts, 250, 2, eventsArchiveFirstID, 0, nil, ""},
		{"empty since starts unbounded", "", 1000, 3, "", 0, nil, ""},
		{"second page fails", "", 500, 2, "", 2, nil, boom.Error()},
		{"columns lack created_at and id", "", 500, 1, "", 0, []string{"other"}, "no created_at and id columns"},
	}
	for _, tt := range tests {
		calls := 0
		read := func(at, id string) (archiveEvents, error) {
			if calls == 0 && id != tt.firstID {
				t.Fatalf("%s: first page after id %q, want %q", tt.name, id, tt.firstID)
			}
			calls++
			if calls == tt.failAt {
				return archiveEvents{}, boom
			}
			cols := tt.columns
			if cols == nil {
				cols = []string{"id", "created_at"}
			}
			var rows [][]string
			for _, row := range all {
				if at != "" && (row[1] < at || (row[1] == at && row[0] <= id)) {
					continue
				}
				rows = append(rows, row)
				if len(rows) == eventsArchivePageSize {
					break
				}
			}
			return archiveEvents{Columns: cols, Rows: rows}, nil
		}
		got, err := eventsArchivePages(read, tt.since, archived, tt.limit)
		if calls != tt.wantCalls {
			t.Fatalf("%s: %d page reads, want %d", tt.name, calls, tt.wantCalls)
		}
		if tt.errText != "" {
			if err == nil || len(got.Rows) != 0 || !strings.Contains(err.Error(), tt.errText) {
				t.Fatalf("%s: got %d rows, err %v; want no rows and error containing %q", tt.name, len(got.Rows), err, tt.errText)
			}
			continue
		}
		var want [][]string
		for _, row := range all {
			if (tt.since == "" || row[1] >= tt.since) && !archived[row[0]] {
				want = append(want, row)
			}
		}
		if len(want) > tt.limit {
			want = want[:tt.limit]
		}
		if err != nil || len(got.Rows) != len(want) {
			t.Fatalf("%s: got %d rows, err %v; want %d rows", tt.name, len(got.Rows), err, len(want))
		}
		for i := range want {
			if got.Rows[i][0] != want[i][0] {
				t.Fatalf("%s: row %d = %s, want %s", tt.name, i, got.Rows[i][0], want[i][0])
			}
		}
	}
}
