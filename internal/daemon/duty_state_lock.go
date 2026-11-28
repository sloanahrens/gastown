package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/gofrs/flock"
)

// lockDutyState blocks until it holds the exclusive lock on the duty record
// under townRoot and returns its release function. The lock keeps writers from
// interleaving a read and write, which would drop a park (gt-64y56r).
func lockDutyState(townRoot string) (release func(), err error) {
	// An empty root would lock where no other writer looks.
	if townRoot == "" {
		return nil, errors.New("lock duty state: no town root")
	}
	path := dutyStatePath(townRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("lock duty state at %s: %w", path, err)
	}
	// The lock file stays: removing it would let a waiter on the old inode
	// and a taker of a new one hold locks at one path together.
	lockPath := path + ".lock"
	lock := flock.New(lockPath)
	if err := lock.Lock(); err != nil {
		return nil, fmt.Errorf("lock duty state at %s: %w", lockPath, err)
	}
	return func() { _ = lock.Unlock() }, nil
}
