package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/landings"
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

// TestDashboardLandingsRetriesAFailedFile holds that a file whose read failed
// is recorded and read again on the next get, beside the files that did read.
func TestDashboardLandingsRetriesAFailedFile(t *testing.T) {
	t.Parallel()
	town := townWithRigs(t, "badrig", "goodrig")
	path := func(rig string) string {
		p, err := landings.Path(town, rig)
		if err != nil {
			t.Fatalf("landings path for %s: %v", rig, err)
		}
		return p
	}
	badPath, goodPath := path("badrig"), path("goodrig")
	if err := os.MkdirAll(filepath.Dir(badPath), 0o755); err != nil {
		t.Fatalf("make the landings directory: %v", err)
	}
	// A directory at the file's path reads as EISDIR, so the first get fails.
	if err := os.Mkdir(badPath, 0o755); err != nil {
		t.Fatalf("make badrig's path a directory: %v", err)
	}
	if err := os.WriteFile(goodPath, []byte(`{"bead":"gt-good"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write goodrig's landings: %v", err)
	}
	beads := func(recs []omRecord) []string {
		var out []string
		for _, rec := range recs {
			out = append(out, rec.Bead)
		}
		return out
	}
	l := newDashLandings(town)
	if got := beads(l.get()); !slices.Equal(got, []string{"gt-good"}) {
		t.Fatalf("get with a failed file = %v, want the file that read beside it", got)
	}
	if !l.failed[badPath] {
		t.Errorf("failed = %v, want %s recorded", l.failed, badPath)
	}
	if _, ok := l.stamps[badPath]; ok {
		t.Errorf("stamps remembers %s after a failed read, want it forgotten", badPath)
	}
	if err := os.Remove(badPath); err != nil {
		t.Fatalf("remove badrig's directory: %v", err)
	}
	if err := os.WriteFile(badPath, []byte(`{"bead":"gt-bad"}`+"\n"), 0o644); err != nil {
		t.Fatalf("repair badrig's landings: %v", err)
	}
	if got := beads(l.get()); !slices.Equal(got, []string{"gt-bad", "gt-good"}) {
		t.Fatalf("get after the repair = %v, want badrig's records beside goodrig's", got)
	}
	if l.failed[badPath] {
		t.Errorf("failed = %v after a good read, want the entry removed", l.failed)
	}
}
