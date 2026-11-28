package daemon

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestDutyStateWriteTakesLock: WriteDutyState writes under the record's lock, so
// a write that cannot take the lock returns the error and leaves no record.
func TestDutyStateWriteTakesLock(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	lockPath := dutyStatePath(town) + ".lock"
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// A self-link fails the open with ELOOP for every uid; a directory there
	// opens and locks on macOS (gt-t6jipa).
	if err := os.Symlink(lockPath, lockPath); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	if err := WriteDutyState(town, now, nil, nil); err == nil {
		t.Fatal("WriteDutyState with the lock unopenable = nil, want an error")
	}
	if _, err := os.Stat(dutyStatePath(town)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the record after a refused write = %v, want fs.ErrNotExist", err)
	}
}
