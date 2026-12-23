package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/metrics"
)

func TestReadCorpusFailed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string // the marker's text; empty with asDir false leaves no marker
		asDir   bool
		want    []corpusFailure
		wantErr bool
	}{
		{name: "two tables in file order, the blank line skipped",
			content: "snapshots.csv\tdisk full\n   \nspans.csv\ttimeout\n",
			want:    []corpusFailure{{Table: "snapshots.csv", Reason: "disk full"}, {Table: "spans.csv", Reason: "timeout"}}},
		{name: "a line with no tab fails with no reason, an empty table is skipped",
			content: "usage.csv\n\tno table\n",
			want:    []corpusFailure{{Table: "usage.csv"}}},
		{name: "no marker is no failures and no error"},
		{name: "a marker that is a directory is an error naming its path", asDir: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, metrics.CorpusFailedName)
			if tt.asDir {
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			} else if tt.content != "" {
				if err := os.WriteFile(path, []byte(tt.content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got, err := readCorpusFailed(dir)
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), path) {
					t.Fatalf("readCorpusFailed(%s) error = %v, want one naming the path", path, err)
				}
				return
			}
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("readCorpusFailed(%s) = %+v, %v; want %+v, nil", path, got, err, tt.want)
			}
		})
	}
}
