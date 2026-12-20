package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
)

// archiveKeptSandboxSeat moves the kept record of rig/name into the archive instead of
// deleting it, so a dropped keep is never lost silently. The archive is named for the
// keep's since stamp. os.Link refuses an archive that is already there, so nothing is
// overwritten, and the record is removed only once the archive holds its bytes.
func archiveKeptSandboxSeat(townRoot, rig, name string, since time.Time) (string, error) {
	return archiveKeptSandboxSeatWith(os.Remove, townRoot, rig, name, since)
}

// archiveKeptSandboxSeatWith holds the body with its removal step injected, so a failed
// removal is tested without changing permissions.
func archiveKeptSandboxSeatWith(remove func(string) error, townRoot, rig, name string, since time.Time) (string, error) {
	src, err := keptSandboxSeatPath(townRoot, rig, name)
	if err != nil {
		return "", fmt.Errorf("naming the kept record of %s/%s: %w", rig, name, err)
	}
	dst := keptSandboxSeatArchivePath(townRoot, rig, name, since)
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("creating the archive directory %s: %w", dir, err)
	}
	if err := os.Link(src, dst); err != nil {
		return "", fmt.Errorf("archiving the kept record %s to %s: %w", src, dst, err)
	}
	if err := remove(src); err != nil {
		return "", fmt.Errorf("removing the kept record %s, now archived at %s: %w", src, dst, err)
	}
	return dst, nil
}

// keptSandboxSeatArchivePath names the archive of a kept record since the given time.
func keptSandboxSeatArchivePath(townRoot, rig, name string, since time.Time) string {
	return filepath.Join(constants.TownRuntimePath(townRoot), "sandbox-seat-kept-archive", rig,
		name+"."+since.UTC().Format("20060102T150405Z")+".json")
}
