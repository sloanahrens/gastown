package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
)

// keptSandboxSeatArchiveStamp is the UTC layout of the since stamp in an archived
// record's file name.
const keptSandboxSeatArchiveStamp = "20060102T150405Z"

// archiveKeptSandboxSeat moves the kept record of rig/name into the archive instead
// of deleting it, so a dropped keep is never lost silently. The archived file is
// named for since, the keep's first pass. It never overwrites: an archive file that
// is already there is an error, and the record stays where it was. It returns the
// archive's path.
func archiveKeptSandboxSeat(townRoot, rig, name string, since time.Time) (string, error) {
	src, err := keptSandboxSeatPath(townRoot, rig, name)
	if err != nil {
		return "", fmt.Errorf("naming the kept record of %s/%s: %w", rig, name, err)
	}
	if _, err := os.Lstat(src); err != nil {
		return "", fmt.Errorf("reading the kept record %s: %w", src, err)
	}
	dir := filepath.Join(constants.TownRuntimePath(townRoot), "sandbox-seat-kept-archive", rig)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("creating the archive directory %s: %w", dir, err)
	}
	dst := filepath.Join(dir, name+"."+since.UTC().Format(keptSandboxSeatArchiveStamp)+".json")
	if _, err := os.Lstat(dst); err == nil {
		return "", fmt.Errorf("archive %s already exists; the kept record stays at %s", dst, src)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("checking the archive %s: %w", dst, err)
	}
	if err := os.Rename(src, dst); err != nil {
		return "", fmt.Errorf("moving the kept record %s to %s: %w", src, dst, err)
	}
	return dst, nil
}
