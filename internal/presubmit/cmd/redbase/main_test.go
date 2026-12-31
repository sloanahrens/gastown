package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
func hasCall(calls []string, dir, sub string) bool {
	return slices.ContainsFunc(calls, func(c string) bool {
		d, s, _ := strings.Cut(c, "|")
		return (dir == "" || d == dir) && strings.Contains(s, sub)
	})
}
func TestRedBaseCheck(t *testing.T) {
	t.Parallel()
	const (
		m1  = "aaaa0000aaaa0000aaaa0000aaaa0000aaaa0000"
		m2  = "bbbb1111bbbb1111bbbb1111bbbb1111bbbb1111"
		two = m1 + "\tland: one\n" + m2 + "\tland: two\n"
	)
	boom := errors.New("boom")
	tests := []struct {
		name, log                           string
		logErr, addErr, removeErr, mkdirErr error
		wantErr                             string
	}{
		{"one landing takes the whole-range path", m1 + "\tland: one\n", nil, nil, nil, nil, ""},
		{"a pin copy over one landing stays whole-range", m1 + "\tland: one\npin\tpin copy\n", nil, nil, nil, nil, ""},
		{"two landings take the per-member path", two, nil, nil, nil, nil, ""},
		{"members error", "", boom, nil, nil, nil, "boom"},
		{"worktree add error", two, nil, boom, nil, nil, "boom"},
		{"worktree remove error", two, nil, nil, boom, nil, "removing the worktree"},
		{"base directory make error", two, nil, nil, nil, boom, "boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			var calls, reads, mkdirs, checks []string
			run := func(dir string, args []string) ([]byte, error) {
				s := strings.Join(args, " ")
				calls = append(calls, dir+"|"+s)
				switch {
				case args[0] == "log":
					return []byte(tt.log), tt.logErr
				case args[0] == "worktree" && args[1] == "add":
					return nil, tt.addErr
				case args[0] == "worktree":
					return nil, tt.removeErr
				}
				return []byte("mb\n"), nil
			}
			runCheck := func(a presubmit.RedBaseAdapters, base, treeDir string, _ io.Writer) (bool, error) {
				_, gerr := a.Git([]string{"probe"})
				_, rerr := a.Read("pkg/a_test.go")
				checks = append(checks, base+" "+treeDir)
				return true, errors.Join(gerr, rerr)
			}
			ok, err := redBaseCheck("origin/main", dir, io.Discard, run, func(d, p string) ([]byte, error) { reads = append(reads, d+"|"+p); return nil, nil }, runCheck, func(d string) error { mkdirs = append(mkdirs, d); return tt.mkdirErr })
			if ok != (tt.wantErr == "") || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) || tt.wantErr == "" && err != nil {
				t.Fatalf("ok = %v, error = %v; want ok %v, error %q", ok, err, tt.wantErr == "", tt.wantErr)
			}
			if tt.wantErr == "" && tt.log != two && (!slices.Equal(checks, []string{"origin/main " + dir}) || hasCall(calls, "", "worktree") || !slices.Contains(reads, "|pkg/a_test.go") || slices.ContainsFunc(calls, func(c string) bool { return !strings.HasPrefix(c, "|") })) {
				t.Errorf("whole-range checks = %v, calls = %v, reads = %v", checks, calls, reads)
			}
			if tt.wantErr == "" && tt.log == two {
				for _, m := range []string{m1, m2} {
					w, baseDir := filepath.Join(dir, "landing-"+m), filepath.Join(dir, "base-landing-"+m)
					if !slices.Contains(checks, m+"^1 "+baseDir) || !hasCall(calls, "", "worktree add --detach --end-of-options "+w+" "+m) || !hasCall(calls, "", "worktree remove --force --end-of-options "+w) || !hasCall(calls, w, "probe") || !slices.Contains(reads, w+"|pkg/a_test.go") || !slices.Contains(mkdirs, baseDir) || strings.HasPrefix(baseDir, w+string(filepath.Separator)) {
						t.Errorf("member %s: checks = %v, calls = %v, reads = %v, mkdirs = %v", m, checks, calls, reads, mkdirs)
					}
				}
			}
		})
	}
}
