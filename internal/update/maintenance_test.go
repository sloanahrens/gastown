package update

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

const (
	maintTestDir     = "/town/.runtime/update"
	maintTestRunID   = "20261103T102200Z-capable"
	maintTestTimeout = 30 * time.Minute
	maintTestPoll    = 15 * time.Second
)

var (
	maintRequestFile = filepath.Join(maintTestDir, "maintenance-request")
	maintResultFile  = filepath.Join(maintTestDir, "maintenance-result.json")
)

// fakeMaintFiles is an in-memory MaintFiles. It implements only that
// interface, so an ArchiveRequest that reached for any other file operation
// would not compile against it.
type fakeMaintFiles struct {
	mu        sync.Mutex
	files     map[string]maintFileEntry
	readErr   map[string]error
	createErr map[string]error
	removeErr map[string]error
}

type maintFileEntry struct {
	data []byte
	mode os.FileMode
}

func newFakeMaintFiles() *fakeMaintFiles {
	return &fakeMaintFiles{
		files:     map[string]maintFileEntry{},
		readErr:   map[string]error{},
		createErr: map[string]error{},
		removeErr: map[string]error{},
	}
}

func (f *fakeMaintFiles) ReadFile(path string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.readErr[path]; err != nil {
		return nil, err
	}
	entry, ok := f.files[path]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	}
	return append([]byte(nil), entry.data...), nil
}

func (f *fakeMaintFiles) CreateExclusive(path string, data []byte, mode os.FileMode) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.createErr[path]; err != nil {
		return err
	}
	if _, ok := f.files[path]; ok {
		return &fs.PathError{Op: "open", Path: path, Err: fs.ErrExist}
	}
	f.files[path] = maintFileEntry{data: append([]byte(nil), data...), mode: mode}
	return nil
}

func (f *fakeMaintFiles) Remove(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.removeErr[path]; err != nil {
		return err
	}
	if _, ok := f.files[path]; !ok {
		return &fs.PathError{Op: "remove", Path: path, Err: fs.ErrNotExist}
	}
	delete(f.files, path)
	return nil
}

// put seeds a file, as a previous run or the daemon would have left it.
func (f *fakeMaintFiles) put(path string, data []byte, mode os.FileMode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[path] = maintFileEntry{data: append([]byte(nil), data...), mode: mode}
}

// entry returns a copy of the file at path, and whether it exists.
func (f *fakeMaintFiles) entry(path string) (maintFileEntry, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry, ok := f.files[path]
	return maintFileEntry{data: append([]byte(nil), entry.data...), mode: entry.mode}, ok
}

func putMaintJSON(t *testing.T, files *fakeMaintFiles, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	files.put(path, data, 0o600)
}

// fakeMaintClock is a Clock whose sleep advances Now, so Wait finishes at once
// and the waits it made are on record. onSleep runs after the clock advances,
// so a test can let the daemon finish between two polls.
type fakeMaintClock struct {
	now     time.Time
	sleeps  []time.Duration
	onSleep func(n int)
}

func newFakeMaintClock(now time.Time) *fakeMaintClock {
	return &fakeMaintClock{now: now}
}

func (c *fakeMaintClock) Now() time.Time { return c.now }

func (c *fakeMaintClock) sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	if c.onSleep != nil {
		c.onSleep(len(c.sleeps))
	}
	return ctx.Err()
}

func maintTestStart() time.Time {
	return time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
}

// The archive names are the wire between the command and a daemon of another
// version, so a rename is a protocol change rather than a local edit.
func TestArchiveFileNames(t *testing.T) {
	t.Parallel()
	if ArchiveRequestFileName != "archive-request" {
		t.Errorf("ArchiveRequestFileName = %q, want %q", ArchiveRequestFileName, "archive-request")
	}
	if ArchiveResultFileName != "archive-result.json" {
		t.Errorf("ArchiveResultFileName = %q, want %q", ArchiveResultFileName, "archive-result.json")
	}
}
