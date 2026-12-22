//go:build unix

package peopleeater

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// operatorKeyOpen opens path read-only and does not follow a symlink: a symlink at path fails
// with errOperatorKeySymlink, so the bytes are read from the file that was stat'ed.
func operatorKeyOpen(path string) (KeyFile, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	switch {
	case errors.Is(err, syscall.ELOOP):
		return nil, errOperatorKeySymlink
	case err != nil:
		return nil, err
	}
	return f, nil
}

// operatorKeyOwner returns the uid that owns info, from the host's stat. ok is false when
// Sys() is not a *syscall.Stat_t, so an owner that cannot be read is never taken as uid 0.
func operatorKeyOwner(info fs.FileInfo) (int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
