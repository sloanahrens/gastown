package presubmit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// RedBaseStableInfo is what RedBaseStableFS.Lstat reports about the redbase parent: whether it is a directory, whether it is a symlink,
// its owner's uid and its permission bits.
type RedBaseStableInfo struct {
	Dir     bool
	Symlink bool
	Uid     int
	Perm    os.FileMode
}

// RedBaseStableFS is the filesystem RedBaseStableDir uses, so a test fakes it.
type RedBaseStableFS interface {
	RemoveAll(path string) error
	MkdirAll(path string, mode os.FileMode) error
	Lstat(path string) (RedBaseStableInfo, error)
}

// RedBaseStableDir returns a mkdirTemp-shaped function that always yields the uid-private base path filepath.Join(tmp,
// fmt.Sprintf("gt-redbase-%d", uid), "base") and ignores its dir and pattern arguments, so the Go build cache is reused across gate runs.
// It refuses a parent that is a symlink, a non-directory, another user's directory or writable by group or others, and it makes and
// checks an absent parent before it touches the child, so nothing is created or removed under a parent that failed the check.
// The Makefile's gate-test recipe, the only caller (`git grep -n 'cmd/redbase'`), runs redbase once per job in the job's own /tmp (gt-nh8o4f).
func RedBaseStableDir(tmp string, uid int, fs RedBaseStableFS) func(dir, pattern string) (string, error) {
	parent := filepath.Join(tmp, fmt.Sprintf("gt-redbase-%d", uid))
	base := filepath.Join(parent, "base")
	return func(_, _ string) (string, error) {
		info, err := fs.Lstat(parent)
		absent := errors.Is(err, os.ErrNotExist)
		if err != nil && !absent {
			return "", fmt.Errorf("redbase stable dir: inspecting %s: %w", parent, err)
		}
		if !absent {
			if err := redBaseStableCheck(parent, uid, info); err != nil {
				return "", err
			}
		} else {
			// Make the parent alone and check what is there before anything under it is touched: a concurrent writer can
			// have put a symlink or its own directory where the make created the parent.
			if err := fs.MkdirAll(parent, 0o700); err != nil {
				return "", fmt.Errorf("redbase stable dir: making %s: %w", parent, err)
			}
			info, err := fs.Lstat(parent)
			if err != nil {
				return "", fmt.Errorf("redbase stable dir: re-inspecting %s: %w", parent, err)
			}
			if err := redBaseStableCheck(parent, uid, info); err != nil {
				return "", err
			}
		}
		if err := fs.RemoveAll(base); err != nil {
			return "", fmt.Errorf("redbase stable dir: removing %s: %w", base, err)
		}
		if err := fs.MkdirAll(base, 0o700); err != nil {
			return "", fmt.Errorf("redbase stable dir: making %s: %w", base, err)
		}
		return base, nil
	}
}

// redBaseStableCheck refuses a parent that is not a plain directory owned by uid and closed to group and others.
func redBaseStableCheck(path string, uid int, info RedBaseStableInfo) error {
	switch {
	case info.Symlink:
		return fmt.Errorf("redbase stable dir: %s is a symlink", path)
	case !info.Dir:
		return fmt.Errorf("redbase stable dir: %s is not a directory", path)
	case info.Uid != uid:
		return fmt.Errorf("redbase stable dir: %s is owned by uid %d, not %d", path, info.Uid, uid)
	case info.Perm&0o022 != 0:
		return fmt.Errorf("redbase stable dir: %s is writable by group or others (mode %o)", path, info.Perm)
	}
	return nil
}
