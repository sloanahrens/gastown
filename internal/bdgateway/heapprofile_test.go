package bdgateway

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestHeapProfileKeepsFive: with six profiles written, the oldest is removed,
// the five newest remain, and a file not named heap-*.pprof is left alone.
func TestHeapProfileKeepsFive(t *testing.T) {
	t.Parallel()
	files := []string{"notes.txt"}
	var removed []string
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	stamp := 0
	now := func() time.Time { stamp++; return base.Add(time.Duration(stamp) * time.Minute) }
	list := func(string) ([]os.DirEntry, error) {
		var entries []os.DirEntry
		for _, name := range files {
			entries = append(entries, fakeDirEntry{name: name})
		}
		return entries, nil
	}
	write := func(_ string, name string) error { files = append(files, name); return nil }
	remove := func(path string) error {
		name := filepath.Base(path)
		removed = append(removed, name)
		files = slices.DeleteFunc(files, func(f string) bool { return f == name })
		return nil
	}
	for i := 0; i < 6; i++ {
		if err := writeHeapProfile("profiles", now, list, remove, write); err != nil {
			t.Fatalf("writeHeapProfile %d: %v", i+1, err)
		}
	}
	if want := []string{"heap-20261218T120100Z.pprof"}; !slices.Equal(removed, want) {
		t.Errorf("removed = %v, want only the oldest %v", removed, want)
	}
	if len(files) != heapProfileKeep+1 || !slices.Contains(files, "notes.txt") {
		t.Errorf("files left = %v, want five profiles and notes.txt untouched", files)
	}
}

// TestHeapProfileWritesFile writes one real profile into a temporary directory:
// it exists under its final heap-<UTC stamp>.pprof name, reads as a gzip
// stream, and leaves no temporary name behind.
func TestHeapProfileWritesFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := WriteHeapProfile(dir); err != nil {
		t.Fatalf("WriteHeapProfile: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("directory entries = %v, want one final profile name and no temporary name", entries)
	}
	name := entries[0].Name()
	stamp := strings.TrimSuffix(strings.TrimPrefix(name, "heap-"), ".pprof")
	if _, err := time.Parse("20060102T150405Z", stamp); err != nil {
		t.Fatalf("profile name %q is not heap-<UTC stamp>.pprof: %v", name, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("profile %s is not a gzip stream: %v", name, err)
	}
	defer zr.Close()
	if _, err := io.Copy(io.Discard, zr); err != nil {
		t.Fatalf("read profile %s: %v", name, err)
	}
}

// TestHeapProfileRefusals drives every failure path: the profile writer, the
// lister and the remover fail, the directory cannot create the temporary file,
// and the rename onto a directory fails with no temporary file left.
func TestHeapProfileRefusals(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	now := func() time.Time { return time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC) }
	okList := func(string) ([]os.DirEntry, error) { return nil, nil }
	okWrite := func(string, string) error { return nil }
	six := []os.DirEntry{fakeDirEntry{"heap-1.pprof"}, fakeDirEntry{"heap-2.pprof"}, fakeDirEntry{"heap-3.pprof"},
		fakeDirEntry{"heap-4.pprof"}, fakeDirEntry{"heap-5.pprof"}, fakeDirEntry{"heap-6.pprof"}}
	for _, tc := range []struct {
		name   string
		write  func(string, string) error
		list   func(string) ([]os.DirEntry, error)
		remove func(string) error
	}{
		{"writer fails", func(string, string) error { return boom }, okList, os.Remove},
		{"lister fails", okWrite, func(string) ([]os.DirEntry, error) { return nil, boom }, os.Remove},
		{"remover fails", okWrite, func(string) ([]os.DirEntry, error) { return six, nil }, func(string) error { return boom }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := writeHeapProfile("profiles", now, tc.list, tc.remove, tc.write); !errors.Is(err, boom) {
				t.Errorf("error = %v, want one naming %v", err, boom)
			}
		})
	}
	t.Run("missing directory", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "missing")
		if err := writeHeapProfile(dir, now, os.ReadDir, os.Remove, writeHeapFile); err == nil {
			t.Error("writeHeapProfile in a missing directory = nil, want the create error")
		}
	})
	t.Run("rename fails", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "heap-20261218T120000Z.pprof"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeHeapProfile(dir, now, os.ReadDir, os.Remove, writeHeapFile); err == nil {
			t.Error("writeHeapProfile over a directory = nil, want the rename error")
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
			t.Errorf("entries after the failed rename = %v, %v; want no temporary file left", entries, err)
		}
	})
}
