//go:build unix

package peopleeater

import (
	"io/fs"
	"syscall"
)

// operatorKeyOwner returns the uid that owns info, from the host's stat. ok is false when
// Sys() is not a *syscall.Stat_t, so an owner that cannot be read is never taken as uid 0.
func operatorKeyOwner(info fs.FileInfo) (int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
