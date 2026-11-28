package tiersweep

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// memstat returns a readFile serving text as memory.stat and refusing other names. In it anon is 4096, inactive_anon 2048, file 8192 and shmem 512, so reading a neighbouring line instead of anon would give a different sum.
func memstat(text string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		if filepath.Base(path) != "memory.stat" {
			return nil, fs.ErrNotExist
		}
		return []byte(text), nil
	}
}

// TestSweepMemRead: ReadMemoryUse sums the anon and shmem lines of memory.stat and neither inactive_anon nor file; an unreadable file and a missing or non-numeric anon or shmem line return 0 and an error naming the file (gt-t95aem).
func TestSweepMemRead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		read  func(string) ([]byte, error)
		want  int64
		file  string
		cause error
	}{
		{"anon plus shmem, not inactive_anon or file", memstat("anon 4096\ninactive_anon 2048\nfile 8192\nshmem 512\n"), 4608, "", nil},
		{"unreadable file", func(string) ([]byte, error) { return nil, fs.ErrNotExist }, 0, "memory.stat", fs.ErrNotExist},
		{"missing anon", memstat("inactive_anon 2048\nfile 8192\nshmem 512\n"), 0, "memory.stat", nil},
		{"missing shmem", memstat("anon 4096\ninactive_anon 2048\nfile 8192\n"), 0, "memory.stat", nil},
		{"anon not a count", memstat("anon lots\nshmem 512\n"), 0, "memory.stat", nil},
		{"shmem not a count", memstat("anon 4096\nshmem lots\n"), 0, "memory.stat", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ReadMemoryUse(tc.read, "container")
			if tc.file == "" {
				if err != nil || got != tc.want {
					t.Fatalf("ReadMemoryUse = %d, %v; want %d", got, err, tc.want)
				}
			} else if err == nil || got != 0 || !strings.Contains(err.Error(), tc.file) || (tc.cause != nil && !errors.Is(err, tc.cause)) {
				t.Fatalf("ReadMemoryUse = %d, %v; want 0 and an error naming %s wrapping its cause", got, err, tc.file)
			}
		})
	}
}
