package daemon

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// updateDutyState runs one locked read-modify-write of the duty record under
// townRoot: lock, read, hand the record and the read error to edit, write what
// edit returns atomically, release. A lock, edit or write error is returned and
// nothing is written; a read error is edit's to interpret.
func updateDutyState(townRoot string, edit func(prior DutyState, readErr error) (DutyState, error)) error {
	path := dutyStatePath(townRoot)
	release, err := lockDutyState(townRoot)
	if err != nil {
		// The inner error names the lock file; this one names the record.
		return fmt.Errorf("update duty state at %s: %w", path, err)
	}
	defer release()
	prior, readErr := ReadDutyState(townRoot)
	next, err := edit(prior, readErr)
	if err != nil {
		return fmt.Errorf("update duty state at %s: %w", path, err)
	}
	if err := atomicfile.EnsureDirAndWriteJSON(path, next); err != nil {
		return fmt.Errorf("update duty state at %s: %w", path, err)
	}
	return nil
}
