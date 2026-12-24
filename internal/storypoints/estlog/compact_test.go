package estlog

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// runStamp is the stamp of a run at 08:00 UTC on 24 December 2026.
const runStamp = "20261224T080000"

// faultFS is the host filesystem with the lock, temp write or rename failing as set.
type faultFS struct {
	osLogFS
	lockErr error
	write   func(path string, data []byte) error
	rename  func(oldname, newname string) error
}

func (f faultFS) Lock(path string) (func(), error) {
	if f.lockErr != nil {
		return nil, f.lockErr
	}
	return f.osLogFS.Lock(path)
}

func (f faultFS) WriteFile(path string, data []byte) error {
	if f.write != nil {
		return f.write(path, data)
	}
	return f.osLogFS.WriteFile(path, data)
}

func (f faultFS) Rename(oldname, newname string) error {
	if f.rename != nil {
		return f.rename(oldname, newname)
	}
	return f.osLogFS.Rename(oldname, newname)
}

// staleLog writes a log whose first gt-a record a later gt-a record supersedes.
func staleLog(t *testing.T) (string, []string) {
	t.Helper()
	stale := sampleRecord("gt-a")
	stale.DescriptionHash = "hash-stale"
	lines := []string{logLine(t, stale), logLine(t, sampleRecord("gt-b")), logLine(t, sampleRecord("gt-a"))}
	return writeLog(t, lines...), lines
}

func TestCompactKeepsTheOldLogAndReportsWhatItDropped(t *testing.T) {
	t.Parallel()
	cutoff := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	town, lines := staleLog(t)
	oldBody := strings.Join(lines, "\n") + "\n"
	keptBody := strings.Join(lines[1:], "\n") + "\n"

	res, err := Compact(town, cutoff, time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if got, err := os.ReadFile(Path(town) + ".pre-compact-" + runStamp); err != nil || string(got) != oldBody {
		t.Errorf("pre-compact file = %q (%v), want the old log %q", got, err, oldBody)
	}
	assertLog(t, town, lines[1:])
	want := CompactResult{
		BytesBefore: len(oldBody), BytesAfter: len(keptBody), LinesBefore: 3, LinesAfter: 2,
		Dropped: []DroppedRecord{{BeadID: "gt-a", DescriptionHash: "hash-stale"}},
	}
	if res.HeapPeak == 0 {
		t.Errorf("Compact HeapPeak = 0, want the heap in use while the rewrite was checked")
	}
	want.HeapPeak = res.HeapPeak // a measured figure, checked above
	if !reflect.DeepEqual(res, want) {
		t.Errorf("Compact result = %+v, want %+v", res, want)
	}
}

func TestCompactWithNothingToDropWritesNothing(t *testing.T) {
	t.Parallel()
	cutoff := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	town := writeLog(t, logLine(t, sampleRecord("gt-a")), logLine(t, sampleRecord("gt-b")))

	res, err := Compact(town, cutoff, time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if res.BytesAfter != res.BytesBefore || res.LinesBefore != 2 || res.LinesAfter != 2 || res.Dropped != nil || res.HeapPeak != 0 {
		t.Errorf("Compact result = %+v, want the log unchanged with nothing dropped", res)
	}
	if got, _ := filepath.Glob(Path(town) + ".pre-compact-*"); len(got) != 0 {
		t.Errorf("pre-compact files = %v, want none", got)
	}
}

func TestCompactRefusedRewriteLeavesTheLogAsItWas(t *testing.T) {
	t.Parallel()
	cutoff := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	short := func(path string, data []byte) error { return osLogFS{}.WriteFile(path, data[:len(data)-1]) }
	tests := []struct {
		name  string
		fsys  faultFS
		plant bool // a file already at the pre-compact name, so the hard link is refused
	}{
		{"temp file reads back short", faultFS{write: short}, false},
		{"old log cannot be kept", faultFS{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town, lines := staleLog(t)
			if tt.plant {
				if err := os.WriteFile(Path(town)+".pre-compact-"+runStamp, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := compactLog(tt.fsys, town, cutoff, now); err == nil || !strings.Contains(err.Error(), Path(town)) {
				t.Fatalf("compactLog = %v, want an error naming %s", err, Path(town))
			}
			assertLog(t, town, lines)
			if _, err := os.Stat(filepath.Join(filepath.Dir(Path(town)), ".estimates.jsonl.tmp")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("temp file after a refused rewrite: stat = %v, want not exist", err)
			}
		})
	}
}

func TestCompactRemovesPreCompactFilesMoreThan14DaysOld(t *testing.T) {
	t.Parallel()
	cutoff := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	town, _ := staleLog(t)
	dir := filepath.Dir(Path(town))
	// Each name with whether the run keeps it: 15 days before goes, exactly 14
	// days stays, and so do the newer file, a name with no stamp and an unrelated file.
	files := map[string]bool{
		"estimates.jsonl.pre-compact-20261209T080000": false,
		"estimates.jsonl.pre-compact-20261210T080000": true,
		"estimates.jsonl.pre-compact-20261220T080000": true,
		"estimates.jsonl.pre-compact-garbage":         true,
		"estimates.jsonl.bak":                         true,
	}
	for name := range files {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Compact(town, cutoff, now); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	for name, keep := range files {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != keep {
			t.Errorf("%s kept = %v, want %v", name, err == nil, keep)
		}
	}
	if _, err := os.Stat(Path(town) + ".pre-compact-" + runStamp); err != nil {
		t.Errorf("the run's own pre-compact file: %v", err)
	}
}

func TestKeepsLastRecordsRefusesABeadThatLostItsLastRecord(t *testing.T) {
	t.Parallel()
	a, b := logLine(t, sampleRecord("gt-a")), logLine(t, sampleRecord("gt-b"))
	old := []byte(a + "\n" + b + "\n")
	if err := keepsLastRecords(old, old); err != nil {
		t.Errorf("same log = %v, want nil", err)
	}
	if err := keepsLastRecords(old, []byte(b+"\n")); err == nil || !strings.Contains(err.Error(), "gt-a") {
		t.Errorf("rewrite without gt-a = %v, want an error naming gt-a", err)
	}
}

func TestPrunePreCompactReportsADirectoryThatCannotBeListed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	err := prunePreCompact(filepath.Join(t.TempDir(), "absent"), "estimates.jsonl", now)
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "listing") {
		t.Errorf("prunePreCompact on a missing directory = %v, want a listing error wrapping os.ErrNotExist", err)
	}
}
