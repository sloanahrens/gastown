package taskfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	// SeatTaskDir is where the runtime archive stages a seat's task directory.
	SeatTaskDir = ".gt/task"
	// SeatTownDir is where it stages the sandbox town root under a seat's root.
	SeatTownDir = "gt"
)

// FindSeatRoot returns the root of the file-mode seat whose worktree holds
// dir, or "" when no ancestor is such a seat, passing over a marker that
// names another mode; a marker it cannot read, and a files marker whose root
// does not hold dir under its sandbox town root, are errors rather than "".
func FindSeatRoot(dir string) (string, error) {
	marker := filepath.Join(SeatTaskDir, ModeFile)
	for cur := dir; ; {
		markerPath := filepath.Join(cur, marker)
		data, err := os.ReadFile(markerPath)
		switch {
		case err == nil:
			if strings.TrimSpace(string(data)) == ModeFiles {
				rel, relErr := filepath.Rel(cur, dir)
				if relErr != nil || (rel != SeatTownDir && !strings.HasPrefix(rel, SeatTownDir+string(filepath.Separator))) {
					return "", fmt.Errorf("%s holds a file-mode marker but %s is not under its sandbox town root, so the marker belongs to another run", markerPath, dir)
				}
				return cur, nil
			}
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR): // a path component that is a file holds no marker
		default:
			return "", fmt.Errorf("the file-mode marker %s cannot be read, so the caller cannot tell whether it writes a bead or its outbox: %w", markerPath, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", nil
		}
		cur = parent
	}
}
