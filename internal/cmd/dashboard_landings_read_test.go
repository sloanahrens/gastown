package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestLoadOMRecordsReturnsItsErrors drives each way loadOMRecords stops.
func TestLoadOMRecordsReturnsItsErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	good := filepath.Join(dir, "good.jsonl")
	if err := os.WriteFile(good, []byte("{\"bead\":\"gt-a\"}\nnot a record\n{\"bead\":\"gt-b\"}\n"), 0o644); err != nil {
		t.Fatalf("write good file: %v", err)
	}
	loop := filepath.Join(dir, "loop.jsonl")
	if err := os.Symlink(loop, loop); err != nil { // ELOOP on open
		t.Fatalf("make self-pointing symlink: %v", err)
	}
	asDir := filepath.Join(dir, "dir.jsonl")
	if err := os.Mkdir(asDir, 0o755); err != nil { // EISDIR on first read
		t.Fatalf("make directory: %v", err)
	}
	tests := []struct {
		name    string
		path    string
		want    []string
		wantErr bool
	}{
		{"missing file is no records and no error", filepath.Join(dir, "missing.jsonl"), nil, false},
		{"open error is returned", loop, nil, true},
		{"read error is returned", asDir, nil, true},
		{"good file returns its records and skips a line that is not one", good, []string{"gt-a", "gt-b"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			recs, err := loadOMRecords(tt.path)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("loadOMRecords(%q) returned no error", tt.path)
				}
				return
			}
			if err != nil {
				t.Fatalf("loadOMRecords(%q) error: %v", tt.path, err)
			}
			var got []string
			for _, rec := range recs {
				got = append(got, rec.Bead)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("loadOMRecords(%q) beads = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}
