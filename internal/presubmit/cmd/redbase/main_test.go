package main

import (
	"errors"
	"os"
	"syscall"
	"testing"

	"github.com/steveyegge/gastown/internal/presubmit"
	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) {
	os.Exit(unittier.Main(m))
}

// redBaseStableFileInfo is an os.FileInfo with no filesystem behind it, so the
// adapter's uid, symlink and permission-bit mapping is tested without a real filesystem.
type redBaseStableFileInfo struct {
	os.FileInfo
	mode os.FileMode
	sys  any
}

func (f redBaseStableFileInfo) Mode() os.FileMode { return f.mode }
func (f redBaseStableFileInfo) IsDir() bool       { return f.mode.IsDir() }
func (f redBaseStableFileInfo) Sys() any          { return f.sys }

func TestRedBaseStableDirAdapterLstat(t *testing.T) {
	t.Parallel()
	stat := &syscall.Stat_t{Uid: 1187}
	check := func(mode os.FileMode, sys any, want presubmit.RedBaseStableInfo) {
		t.Helper()
		fs := redBaseStableFS{lstat: func(string) (os.FileInfo, error) { return redBaseStableFileInfo{mode: mode, sys: sys}, nil }}
		if got, err := fs.Lstat("/gt-redbase"); err != nil || got != want {
			t.Fatalf("Lstat(%o) = %+v, %v; want %+v", mode, got, err, want)
		}
	}
	check(os.ModeDir|0o700, stat, presubmit.RedBaseStableInfo{Dir: true, Uid: 1187, Perm: 0o700})
	check(os.ModeSymlink|0o777, stat, presubmit.RedBaseStableInfo{Symlink: true, Uid: 1187, Perm: 0o777})
	check(os.ModeDir, nil, presubmit.RedBaseStableInfo{Dir: true, Uid: -1}) // no owner reported
}

func TestRedBaseStableDirAdapterLstatError(t *testing.T) {
	t.Parallel()
	fs := redBaseStableFS{lstat: func(string) (os.FileInfo, error) { return nil, os.ErrPermission }}
	if _, err := fs.Lstat("/gt-redbase"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("err = %v, want %v", err, os.ErrPermission)
	}
}
