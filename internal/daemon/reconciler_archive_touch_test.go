package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// writeArchiveAt writes name under dir and dates it at mod.
func writeArchiveAt(t *testing.T, dir, name string, mod time.Time) {
	t.Helper()
	mustNoErr(t, os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600))
	mustNoErr(t, os.Chtimes(filepath.Join(dir, name), mod, mod))
}

// TestReconcilerArchiveTouchNewest pins that only the newest dolt-log file is
// stamped, at the given time, while an events file and a newer directory are
// left alone.
func TestReconcilerArchiveTouchNewest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	older := time.Date(2026, 11, 25, 3, 0, 0, 0, time.UTC)
	newer, later := older.Add(24*time.Hour), older.Add(48*time.Hour)
	writeArchiveAt(t, dir, "dolt-log-gt-20261125.csv.gz", older)
	want := filepath.Join(dir, "dolt-log-hq-20261126.csv.gz")
	writeArchiveAt(t, dir, "dolt-log-hq-20261126.csv.gz", newer)
	writeArchiveAt(t, dir, "events-gt-20261127.csv.gz", later)
	subdir := filepath.Join(dir, "dolt-log-zz-20261128.csv.gz")
	mustNoErr(t, os.Mkdir(subdir, 0o755))
	mustNoErr(t, os.Chtimes(subdir, later, later))
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	touched := ""
	var times []time.Time
	chtimes := func(path string, a, m time.Time) error {
		touched, times = path, append(times, a, m)
		return os.Chtimes(path, a, m)
	}
	if err := touchNewestCommitArchive(dir, at, chtimes); err != nil {
		t.Fatalf("touchNewestCommitArchive: %v", err)
	}
	if touched != want || len(times) != 2 || !times[0].Equal(at) || !times[1].Equal(at) {
		t.Fatalf("stamped %s at %v, want only %s at %v", touched, times, want, at)
	}
}

// TestReconcilerArchiveTouchRefusals pins that a run which cannot record itself
// is an error naming what failed, never a silent success.
func TestReconcilerArchiveTouchRefusals(t *testing.T) {
	t.Parallel()
	boom := errors.New("chtimes refused")
	mod := time.Date(2026, 11, 25, 3, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		suffix  string
		names   []string
		symlink string
		chtimes func(string, time.Time, time.Time) error
		wantErr error
	}{
		{"missing dir", "absent", nil, "", os.Chtimes, os.ErrNotExist},
		{"no dolt-log file", "", []string{"events-gt-20261127.csv.gz"}, "", os.Chtimes, nil},
		{"dangling symlink", "", nil, "dolt-log-gt-20261125.csv.gz", os.Chtimes, os.ErrNotExist},
		{"chtimes fails", "", []string{"dolt-log-gt-20261125.csv.gz"}, "", func(string, time.Time, time.Time) error { return boom }, boom},
	}
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), tt.suffix)
			for _, name := range tt.names {
				writeArchiveAt(t, dir, name, mod)
			}
			if tt.symlink != "" {
				mustNoErr(t, os.Symlink("missing", filepath.Join(dir, tt.symlink)))
			}
			err := touchNewestCommitArchive(dir, at, tt.chtimes)
			if err == nil {
				t.Fatalf("touchNewestCommitArchive(%s) = nil, want an error", dir)
			}
			if !strings.Contains(err.Error(), dir) || (tt.wantErr != nil && !errors.Is(err, tt.wantErr)) {
				t.Errorf("error = %v, named %s: want it to wrap %v", err, dir, tt.wantErr)
			}
		})
	}
}
