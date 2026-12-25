package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// TestEventsPageSizesReader: the sizes read exports the size query under event_sizes and returns value_bytes in order (gt-wmmkb0).
func TestEventsPageSizesReader(t *testing.T) {
	t.Parallel()
	const bound, id = "2026-10-30 10:00:00", "11111111-1111-1111-1111-111111111111"
	d, exportDir := eventsPageReaderDaemon(t)
	body := `{"id":"e1","created_at":"2026-10-31 10:00:00","value_bytes":10}
{"id":"e2","created_at":"2026-10-31 10:00:01","value_bytes":400}
{"id":"e3","created_at":"2026-10-31 10:00:01","value_bytes":0}`
	var table, stage, query string
	export := func(name string, q beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
		table, stage = name, dir
		inline, err := q.Inline()
		if err != nil {
			return 0, err
		}
		query = inline
		return 3, os.WriteFile(filepath.Join(dir, "event_sizes.jsonl"), []byte(body), 0644)
	}
	sizes, err := d.eventsPageSizesReader("gt", "/data", time.Minute, export)(bound, id, 3)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if want := []int64{10, 400, 0}; !slices.Equal(sizes, want) {
		t.Errorf("sizes = %v, want %v", sizes, want)
	}
	want, err := beadsql.BackupEventsPageSizes("gt", bound, id, 3).Inline()
	if err != nil {
		t.Fatal(err)
	}
	if table != "event_sizes" || query != want {
		t.Errorf("exporter got table %q query %q, want event_sizes and %q", table, query, want)
	}
	if wantParent := filepath.Join(exportDir, eventsIncomingDir); filepath.Dir(stage) != wantParent {
		t.Errorf("stage parent = %s, want %s", filepath.Dir(stage), wantParent)
	}
	if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the stage %s survived the read: %v", stage, err)
	}
}

// TestReadEventsPageSizesRefusals: every refusal names the database and the events table (gt-wmmkb0).
func TestReadEventsPageSizesRefusals(t *testing.T) {
	t.Parallel()
	boom := errors.New("the dolt read timed out")
	write := func(body string) jsonlTableExporter {
		return func(_ string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
			return 1, os.WriteFile(filepath.Join(dir, "event_sizes.jsonl"), []byte(body), 0644)
		}
	}
	fail := func(string, beadsql.Query, string, string, time.Duration) (int, error) { return 0, boom }
	noWrite := func(string, beadsql.Query, string, string, time.Duration) (int, error) { return 1, nil }
	for _, tc := range []struct {
		name, db string
		export   jsonlTableExporter
		err      error
		block    bool
	}{
		{"a failed export", "gt", fail, boom, false},
		{"a row without value_bytes", "gt", write(`{"id":"e1","created_at":"2026-10-31 10:00:00"}`), nil, false},
		{"a bad database name", "../gt", write(`{"value_bytes":1}`), nil, false},
		{"an export reporting rows it did not write", "gt", noWrite, nil, false},
		{"a stage that cannot be listed", "gt", func(_ string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
			return 1, os.RemoveAll(dir)
		}, nil, false},
		{"an unreadable shard", "gt", func(_ string, _ beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
			return 1, os.Mkdir(filepath.Join(dir, "event_sizes.jsonl"), 0755)
		}, nil, false},
		{"an incoming directory in the way", "gt", write(`{"value_bytes":1}`), nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, exportDir := eventsPageReaderDaemon(t)
			if tc.block {
				if err := os.MkdirAll(exportDir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(exportDir, eventsIncomingDir), []byte("in the way"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			_, err := d.eventsPageSizesReader(tc.db, "/data", time.Minute, tc.export)("", "", 3)
			if err == nil || (tc.err != nil && !errors.Is(err, tc.err)) {
				t.Fatalf("read error = %v, want an error wrapping %v", err, tc.err)
			}
			if !strings.Contains(err.Error(), tc.db) || !strings.Contains(err.Error(), "events table") {
				t.Errorf("error %q does not name %q and the events table", err, tc.db)
			}
		})
	}
}
