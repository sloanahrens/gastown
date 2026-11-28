package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gofrs/flock"
)

// TestDutyStateLockHeld: the lock is held until release, then free; the file stays.
func TestDutyStateLockHeld(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	release, err := lockDutyState(town)
	if err != nil {
		t.Fatalf("lockDutyState: %v", err)
	}
	lockPath := dutyStatePath(town) + ".lock"
	second := flock.New(lockPath)
	if ok, err := second.TryLock(); err != nil || ok {
		t.Fatalf("a second TryLock while the state is locked = %v, %v; want false with no error", ok, err)
	}

	release()
	if ok, err := second.TryLock(); err != nil || !ok {
		t.Fatalf("a second TryLock after release = %v, %v; want true", ok, err)
	}
	_ = second.Unlock()
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("Stat of %s after release = %v, want the lock file still there", lockPath, err)
	}
}

// TestDutyStateLockRefusals: each way lockDutyState cannot take the lock
// returns the error and no release function.
func TestDutyStateLockRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		set  func(*testing.T) string
	}{
		{"an empty town root", func(*testing.T) string { return "" }},
		{"a daemon path that is a regular file", func(t *testing.T) string {
			town := t.TempDir()
			// A file where the daemon directory belongs makes MkdirAll fail.
			if err := os.WriteFile(filepath.Dir(dutyStatePath(town)), nil, 0o600); err != nil {
				t.Fatalf("writing the blocker: %v", err)
			}
			return town
		}},
		{"a lock path that is a symbolic link to itself", func(t *testing.T) string {
			town := t.TempDir()
			lockPath := dutyStatePath(town) + ".lock"
			// A self-link fails the open with ELOOP for every uid; a directory
			// there opens and locks on macOS (gt-t6jipa).
			if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
				t.Fatalf("creating the daemon directory: %v", err)
			}
			if err := os.Symlink(lockPath, lockPath); err != nil {
				t.Fatalf("linking %s to itself: %v", lockPath, err)
			}
			return town
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			release, err := lockDutyState(tc.set(t))
			if err == nil {
				t.Fatal("lockDutyState returned no error")
			}
			if release != nil {
				t.Error("lockDutyState returned a release function with its error")
			}
		})
	}
}
