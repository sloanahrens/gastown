package presubmit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// RedBaseStableInfo is what RedBaseStableFS.Lstat reports about the redbase parent: whether it is a directory, whether it is a symlink, and its owner's uid.
type RedBaseStableInfo struct {
	Dir     bool
	Symlink bool
	Uid     int
}

// RedBaseStableFS is the filesystem RedBaseStableDir uses, so a test fakes it.
type RedBaseStableFS interface {
	RemoveAll(path string) error
	MkdirAll(path string, mode os.FileMode) error
	Lstat(path string) (RedBaseStableInfo, error)
}

// RedBaseStableDir returns a mkdirTemp-shaped function that always yields
// filepath.Join(tmp, fmt.Sprintf("gt-redbase-%d", uid), "base") and ignores its
// dir and pattern arguments, so the Go build cache the gate fills is reused from
// one gate run to the next (gt-nh8o4f).
//
// The parent is private to uid: the child is made 0o700 (and MkdirAll makes a
// missing parent 0o700 too), and Lstat must report a directory that is not a
// symlink owned by uid, or the call errors naming the path and makes nothing.
// An absent parent is the first run, which the call creates. A leftover child is
// removed before the new one is made, so a second call clears the first tree.
//
// One stable path is safe because the gate-test recipe in the Makefile runs
// redbase once per gate job, in that job's own container and /tmp:
// `git grep -n 'cmd/redbase'` shows that recipe as the only caller.
func RedBaseStableDir(tmp string, uid int, fs RedBaseStableFS) func(dir, pattern string) (string, error) {
	parent := filepath.Join(tmp, fmt.Sprintf("gt-redbase-%d", uid))
	base := filepath.Join(parent, "base")
	return func(_, _ string) (string, error) {
		info, err := fs.Lstat(parent)
		switch {
		case errors.Is(err, os.ErrNotExist):
			// The parent is absent; making the child below makes it too.
		case err != nil:
			return "", fmt.Errorf("redbase stable dir: inspecting %s: %w", parent, err)
		case info.Symlink:
			return "", fmt.Errorf("redbase stable dir: %s is a symlink", parent)
		case !info.Dir:
			return "", fmt.Errorf("redbase stable dir: %s is not a directory", parent)
		case info.Uid != uid:
			return "", fmt.Errorf("redbase stable dir: %s is owned by uid %d, not %d", parent, info.Uid, uid)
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
