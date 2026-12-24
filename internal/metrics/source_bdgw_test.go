package metrics

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// bdgwTestRow is one row in the shape the daemon writes.
func bdgwTestRow(ts string, seq, peak, capacity, refused int) string {
	return fmt.Sprintf(`{"ts":%q,"window_seq":%d,"window_peak":%d,"capacity":%d,"refused":%d}`+"\n", ts, seq, peak, capacity, refused)
}

// bdgwTestPath is one day's gateway file under the test town.
func bdgwTestPath(date string) string {
	return filepath.Join("/town", ".runtime", "metrics", "bdgw", date+".jsonl")
}

// TestBDGWRollsTheHour runs the snapshot at 00:30 UTC, so the hour starts at
// 23:30. A nil want is a case that must error with no columns: no file, only old
// rows, a half-written row, a bad row, and a file that cannot be read.
func TestBDGWRollsTheHour(t *testing.T) {
	t.Parallel()
	today, yesterday := bdgwTestPath("2026-12-24"), bdgwTestPath("2026-12-23")
	cols := func(peak, capacity, refused uint64) map[string]any {
		return map[string]any{"bdgw_slot_peak_1h": peak, "bdgw_slot_capacity": capacity, "bdgw_refused_1h": refused}
	}
	tests := []struct {
		name    string
		files   map[string]string
		want    map[string]any
		readErr error
	}{
		{name: "peak across midnight", files: map[string]string{
			yesterday: bdgwTestRow("2026-12-23T23:00:00Z", 1, 9, 8, 0) + bdgwTestRow("2026-12-23T23:55:00Z", 2, 5, 8, 0),
			today:     bdgwTestRow("2026-12-24T00:10:00Z", 3, 2, 10, 0),
		}, want: cols(5, 10, 0)},
		{name: "refused drops mid-hour", files: map[string]string{today: bdgwTestRow("2026-12-24T00:05:00Z", 5, 1, 8, 10) +
			bdgwTestRow("2026-12-24T00:10:00Z", 6, 2, 8, 14) + bdgwTestRow("2026-12-24T00:15:00Z", 1, 4, 8, 3) +
			bdgwTestRow("2026-12-24T00:20:00Z", 2, 3, 8, 7)}, want: cols(4, 8, 11)},
		{name: "baseline before the hour, restart at the boundary", files: map[string]string{
			yesterday: bdgwTestRow("2026-12-23T23:29:00Z", 100, 9, 32, 10) + bdgwTestRow("2026-12-23T23:30:00Z", 101, 2, 32, 14),
			today:     bdgwTestRow("2026-12-24T00:05:00Z", 1, 4, 32, 3),
		}, want: cols(4, 32, 7)},
		{name: "restart with a higher total", files: map[string]string{
			yesterday: bdgwTestRow("2026-12-23T23:29:00Z", 100, 1, 32, 2),
			today:     bdgwTestRow("2026-12-24T00:05:00Z", 1, 1, 32, 5),
		}, want: cols(1, 32, 5)},
		{name: "half-written last line", files: map[string]string{today: bdgwTestRow("2026-12-24T00:05:00Z", 1, 2, 8, 1) +
			`{"ts":"2026-12-24T00:20:00Z","window_seq":2,"window_peak":9,"capacity":8,"refused":5}`}, want: cols(2, 8, 0)},
		{name: "no file"},
		{name: "only old rows", files: map[string]string{today: bdgwTestRow("2026-12-23T22:00:00Z", 1, 9, 8, 0)}},
		{name: "only a half-written row", files: map[string]string{today: `{"ts":"2026-12-24T00:05:00Z","window_seq":1,"window_peak":2,"capacity":8,"refused":1}`}},
		{name: "a row with no refused", files: map[string]string{today: `{"ts":"2026-12-24T00:05:00Z","window_seq":1,"window_peak":2,"capacity":8}` + "\n"}},
		{name: "a row that is not JSON", files: map[string]string{today: "{\"ts\":\n"}},
		{name: "a row with a bad ts", files: map[string]string{today: `{"ts":"noon","window_seq":1,"window_peak":2,"capacity":8,"refused":1}` + "\n"}},
		{name: "an unreadable file", readErr: fs.ErrPermission},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := Env{
				Town: "/town",
				Now:  func() time.Time { return time.Date(2026, 12, 24, 0, 30, 0, 0, time.UTC) },
				ReadFile: func(path string) ([]byte, error) {
					if tc.readErr != nil {
						return nil, tc.readErr
					}
					if data, ok := tc.files[path]; ok {
						return []byte(data), nil
					}
					return nil, fs.ErrNotExist
				},
			}
			got, err := bdgwSource{}.Collect(context.Background(), env)
			if tc.want == nil {
				if err == nil || got != nil {
					t.Fatalf("Collect = %v, %v, want an error and no columns", got, err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Collect = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}
