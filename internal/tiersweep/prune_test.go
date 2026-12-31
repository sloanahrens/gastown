package tiersweep

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeInfo is one path's Lstat answer in a prune test.
type fakeInfo struct {
	name    string
	size    int64
	mode    fs.FileMode
	modTime time.Time
}

func (i fakeInfo) Name() string       { return i.name }
func (i fakeInfo) Size() int64        { return i.size }
func (i fakeInfo) Mode() fs.FileMode  { return i.mode }
func (i fakeInfo) ModTime() time.Time { return i.modTime }
func (i fakeInfo) IsDir() bool        { return i.mode.IsDir() }
func (i fakeInfo) Sys() any           { return nil }

// dirInfo is a real directory's Lstat answer.
func dirInfo(name string, size int64, modTime time.Time) fakeInfo {
	return fakeInfo{name: name, size: size, mode: fs.ModeDir | 0o755, modTime: modTime}
}

// linkToDir is the Lstat answer a symlink gets in this test, carrying the
// symlink bit and IsDir as the target would answer it: that shapes the row so
// the symlink test alone rejects it, and dropping that test turns the row red
// (the mutation gt-xk9my records for this case).
func linkToDir(name string, modTime time.Time) fakeInfo {
	return fakeInfo{name: name, mode: fs.ModeSymlink | fs.ModeDir | 0o777, modTime: modTime}
}

// pruneNow is the clock every prune test reads, and pruneOld the modification
// time a directory past PruneMaxAge takes.
var (
	pruneNow = time.Date(2026, time.October, 30, 12, 0, 0, 0, time.UTC)
	pruneOld = pruneNow.Add(-72 * time.Hour)
)

// pruneFake is the Host a prune test reads: a directory listing, the Lstat
// answer per path, and the removals it saw. No path on disk is touched.
func pruneFake(t *testing.T, entries ...fs.DirEntry) *fakeHost {
	t.Helper()
	return &fakeHost{
		env:      map[string]string{},
		listings: map[string][]fs.DirEntry{"/tmp": entries},
		infos: map[string]fs.FileInfo{
			"/tmp/tier-sweep.aaa":  dirInfo("tier-sweep.aaa", 4096, pruneOld),
			"/tmp/tier-sweep.bbb":  dirInfo("tier-sweep.bbb", 8192, pruneOld),
			"/tmp/tier-sweep.new":  dirInfo("tier-sweep.new", 4096, pruneNow.Add(-time.Hour)),
			"/tmp/tier-sweep.link": linkToDir("tier-sweep.link", pruneOld),
			"/tmp/tier-sweep.file": fakeInfo{name: "tier-sweep.file", size: 12, mode: 0o644, modTime: pruneOld},
			"/tmp/other-dir":       dirInfo("other-dir", 4096, pruneOld),
		},
	}
}

// TestPruneRemovesOnlyOldTierSweepDirs: of a listing holding old and new
// tier-sweep directories, a name that only contains the pattern, the bare
// pattern, a path separator, a regular file and a symlink, only the old real
// directories are candidates, and Prune deletes exactly them.
func TestPruneRemovesOnlyOldTierSweepDirs(t *testing.T) {
	t.Parallel()
	// x-tier-sweep.y, tier-sweep. and sub/tier-sweep.z have no Lstat answer: a
	// prune that looked at them would fail with a missing path, so the fake
	// proves the name test runs before the read.
	f := pruneFake(t,
		fs.FileInfoToDirEntry(dirInfo("tier-sweep.bbb", 8192, pruneOld)),
		fs.FileInfoToDirEntry(dirInfo("tier-sweep.aaa", 4096, pruneOld)),
		fs.FileInfoToDirEntry(dirInfo("tier-sweep.new", 4096, pruneNow.Add(-time.Hour))),
		fs.FileInfoToDirEntry(linkToDir("tier-sweep.link", pruneOld)),
		fs.FileInfoToDirEntry(fakeInfo{name: "tier-sweep.file", size: 12, mode: 0o644, modTime: pruneOld}),
		fs.FileInfoToDirEntry(dirInfo("other-dir", 4096, pruneOld)),
		fs.FileInfoToDirEntry(dirInfo("x-tier-sweep.y", 4096, pruneOld)),
		fs.FileInfoToDirEntry(dirInfo("tier-sweep.", 4096, pruneOld)),
		fs.FileInfoToDirEntry(dirInfo("sub/tier-sweep.z", 4096, pruneOld)),
	)
	host := f.host()

	got, err := PruneCandidates(host, "/tmp", pruneNow, PruneMaxAge)
	if err != nil {
		t.Fatalf("PruneCandidates: %v", err)
	}
	want := []PruneEntry{
		{Path: "/tmp/tier-sweep.aaa", Age: 72 * time.Hour, Size: 4096},
		{Path: "/tmp/tier-sweep.bbb", Age: 72 * time.Hour, Size: 8192},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PruneCandidates = %+v, want %+v", got, want)
	}
	if !reflect.DeepEqual(f.readDirs, []string{"/tmp"}) {
		t.Errorf("ReadDir called on %q, want just /tmp", f.readDirs)
	}

	removed, err := Prune(host, "/tmp", pruneNow, PruneMaxAge)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if !reflect.DeepEqual(removed, []string{"/tmp/tier-sweep.aaa", "/tmp/tier-sweep.bbb"}) {
		t.Errorf("removed = %q, want the two candidates in path order", removed)
	}
	if !reflect.DeepEqual(f.removed, removed) {
		t.Errorf("RemoveAll saw %q, want exactly the returned candidates %q", f.removed, removed)
	}
}

// TestPruneReportsEveryFailure: a listing it cannot read stops the prune with
// that error, and a directory it cannot delete leaves the others deleted.
func TestPruneReportsEveryFailure(t *testing.T) {
	t.Parallel()
	t.Run("an unreadable directory", func(t *testing.T) {
		t.Parallel()
		f := pruneFake(t)
		f.readErr = errors.New("permission denied")
		if removed, err := Prune(f.host(), "/tmp", pruneNow, PruneMaxAge); removed != nil || err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("Prune = %q, %v, want no removals and the read error", removed, err)
		}
		if len(f.removed) != 0 {
			t.Errorf("RemoveAll ran despite the read error: %q", f.removed)
		}
	})
	t.Run("a path it cannot describe", func(t *testing.T) {
		t.Parallel()
		// Lstat fails for a reason other than a vanished path: the prune stops,
		// because it cannot tell what the entry is.
		f := pruneFake(t,
			fs.FileInfoToDirEntry(dirInfo("tier-sweep.aaa", 4096, pruneOld)),
			fs.FileInfoToDirEntry(dirInfo("tier-sweep.denied", 4096, pruneOld)),
		)
		f.infoErrs = map[string]error{"/tmp/tier-sweep.denied": errors.New("permission denied")}
		removed, err := Prune(f.host(), "/tmp", pruneNow, PruneMaxAge)
		if removed != nil || err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("Prune = %q, %v, want no removals and the Lstat error", removed, err)
		}
		if len(f.removed) != 0 {
			t.Errorf("RemoveAll ran despite the Lstat error: %q", f.removed)
		}
	})
	t.Run("an entry another sweep pruned first", func(t *testing.T) {
		t.Parallel()
		// The listing names an entry that is gone by the time it is described,
		// as a concurrent sweep's prune leaves it: it is skipped, and the
		// candidates beside it are still removed.
		f := pruneFake(t,
			fs.FileInfoToDirEntry(dirInfo("tier-sweep.aaa", 4096, pruneOld)),
			fs.FileInfoToDirEntry(dirInfo("tier-sweep.missing", 4096, pruneOld)),
		)
		removed, err := Prune(f.host(), "/tmp", pruneNow, PruneMaxAge)
		if err != nil {
			t.Fatalf("Prune: %v, want the vanished entry skipped", err)
		}
		if !reflect.DeepEqual(removed, []string{"/tmp/tier-sweep.aaa"}) {
			t.Errorf("removed = %q, want the candidate that was still there", removed)
		}
		if !reflect.DeepEqual(f.removed, []string{"/tmp/tier-sweep.aaa"}) {
			t.Errorf("RemoveAll saw %q, want only the entry that was still there", f.removed)
		}
	})
	t.Run("one directory it cannot delete", func(t *testing.T) {
		t.Parallel()
		f := pruneFake(t,
			fs.FileInfoToDirEntry(dirInfo("tier-sweep.aaa", 4096, pruneOld)),
			fs.FileInfoToDirEntry(dirInfo("tier-sweep.bbb", 8192, pruneOld)),
		)
		f.removeErr = map[string]error{"/tmp/tier-sweep.aaa": errors.New("busy")}
		removed, err := Prune(f.host(), "/tmp", pruneNow, PruneMaxAge)
		if err == nil || !strings.Contains(err.Error(), "busy") {
			t.Errorf("Prune error = %v, want the failed removal", err)
		}
		if !reflect.DeepEqual(removed, []string{"/tmp/tier-sweep.bbb"}) {
			t.Errorf("removed = %q, want the candidate that could be deleted", removed)
		}
		if !reflect.DeepEqual(f.removed, []string{"/tmp/tier-sweep.aaa", "/tmp/tier-sweep.bbb"}) {
			t.Errorf("RemoveAll saw %q, want every candidate tried", f.removed)
		}
	})
}

// TestRemoveTree: a failed removal is retried once after MakeWritable, and a nil
// MakeWritable gives the first error with no retry.
func TestRemoveTree(t *testing.T) {
	t.Parallel()
	errDenied := errors.New("permission denied")
	errNotEmpty := errors.New("directory not empty")
	errChmod := errors.New("operation not permitted")
	tests := []struct {
		name       string
		removes    []error // what each RemoveAll call returns, in order
		writeErr   error
		noWritable bool
		wantErrs   []error // each matched with errors.Is; none wants nil
		wantCalls  int
		wantWrites int
	}{
		{name: "first removal succeeds", removes: []error{nil}, wantCalls: 1},
		{name: "second removal succeeds", removes: []error{errDenied, nil}, wantCalls: 2, wantWrites: 1},
		{name: "both fail, MakeWritable fails", removes: []error{errDenied, errNotEmpty}, writeErr: errChmod, wantErrs: []error{errNotEmpty, errChmod}, wantCalls: 2, wantWrites: 1},
		{name: "MakeWritable nil", removes: []error{errDenied}, noWritable: true, wantErrs: []error{errDenied}, wantCalls: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls, writes int
			host := Host{RemoveAll: func(string) error { calls++; return tc.removes[calls-1] }}
			if !tc.noWritable {
				host.MakeWritable = func(string) error { writes++; return tc.writeErr }
			}
			err := removeTree(host, "/tmp/tier-sweep.aB12")
			if (err == nil) != (len(tc.wantErrs) == 0) {
				t.Errorf("removeTree = %v, want an error: %t", err, len(tc.wantErrs) > 0)
			}
			for _, want := range tc.wantErrs {
				if !errors.Is(err, want) {
					t.Errorf("removeTree = %v, want it to match %v", err, want)
				}
			}
			if calls != tc.wantCalls || writes != tc.wantWrites {
				t.Errorf("RemoveAll ran %d times and MakeWritable %d, want %d and %d", calls, writes, tc.wantCalls, tc.wantWrites)
			}
		})
	}
}

// TestPruneCountsFailedRemovals: one stuck directory does not stop the others,
// and the error counts the failures and wraps the first.
func TestPruneCountsFailedRemovals(t *testing.T) {
	t.Parallel()
	f := pruneFake(t,
		fs.FileInfoToDirEntry(dirInfo("tier-sweep.aaa", 4096, pruneOld)),
		fs.FileInfoToDirEntry(dirInfo("tier-sweep.bbb", 8192, pruneOld)),
		fs.FileInfoToDirEntry(dirInfo("tier-sweep.ccc", 4096, pruneOld)),
	)
	f.infos["/tmp/tier-sweep.ccc"] = dirInfo("tier-sweep.ccc", 4096, pruneOld)
	errBusy := errors.New("device or resource busy")
	f.removeErr = map[string]error{"/tmp/tier-sweep.bbb": errBusy}
	removed, err := Prune(f.host(), "/tmp", pruneNow, PruneMaxAge)
	if err == nil || !strings.Contains(err.Error(), "1 of 3 could not be removed") || !errors.Is(err, errBusy) {
		t.Errorf("Prune error = %v, want the count 1 of 3 and the failed removal", err)
	}
	if want := []string{"/tmp/tier-sweep.aaa", "/tmp/tier-sweep.ccc"}; !reflect.DeepEqual(removed, want) {
		t.Errorf("removed = %q, want %q", removed, want)
	}
}

// TestMakeWritable: only the read-only directory under root gains the write bit,
// never the file, the symlink or the directory the link names.
func TestMakeWritable(t *testing.T) {
	t.Parallel()
	root, outside := t.TempDir(), t.TempDir()
	ro, target := filepath.Join(root, "ro"), filepath.Join(outside, "target")
	for _, err := range []error{
		os.Mkdir(ro, 0o755), os.Mkdir(target, 0o755),
		os.WriteFile(filepath.Join(ro, "file"), []byte("x"), 0o644),
		os.Symlink(target, filepath.Join(ro, "link")),
		os.Chmod(ro, 0o555), os.Chmod(target, 0o555),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if ProcessHost.MakeWritable == nil {
		t.Error("ProcessHost.MakeWritable = nil, want makeWritable over chmodDirUnder")
	}
	errChmod := errors.New("operation not permitted")
	if err := makeWritable(root, func(string, fs.FileMode) error { return errChmod }); !errors.Is(err, errChmod) {
		t.Errorf("makeWritable with a failing chmod = %v, want the chmod error", err)
	}
	if err := makeWritable(filepath.Join(root, "missing"), os.Chmod); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("makeWritable on a missing root = %v, want a not-exist error", err)
	}
	var chmodded []string
	record := func(path string, mode fs.FileMode) error {
		chmodded = append(chmodded, path)
		return os.Chmod(path, mode)
	}
	if err := makeWritable(root, record); err != nil {
		t.Fatalf("makeWritable: %v", err)
	}
	if want := []string{ro}; !reflect.DeepEqual(chmodded, want) {
		t.Errorf("chmod saw %q, want just %q", chmodded, want)
	}
	if info, err := os.Stat(ro); err != nil || info.Mode().Perm()&0o200 == 0 {
		t.Errorf("%s after makeWritable = %v, %v, want the write bit", ro, info, err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o555 {
		t.Errorf("%s after makeWritable = %v, %v, want its mode unchanged", target, info, err)
	}
}

// TestMakeWritableKeepsSticky: gaining the write bit keeps the directory's
// sticky mode, which a Perm() mask would drop.
func TestMakeWritableKeepsSticky(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "sticky")
	for _, err := range []error{os.Mkdir(dir, 0o755), os.Chmod(dir, 0o555|fs.ModeSticky)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	var got fs.FileMode
	if err := makeWritable(root, func(_ string, mode fs.FileMode) error { got = mode; return nil }); err != nil {
		t.Fatalf("makeWritable: %v", err)
	}
	if want := 0o755 | fs.ModeSticky; got != want {
		t.Errorf("chmod mode = %v, want %v", got, want)
	}
}

// TestChmodDirUnder: the mode goes on an opened directory handle inside root,
// so a link that leaves the root, a file, a missing root and a relative path
// under an absolute root are refused without changing any mode.
func TestChmodDirUnder(t *testing.T) {
	t.Parallel()
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	roDir := func(t *testing.T, dir string) {
		t.Helper()
		must(t, os.Mkdir(dir, 0o755))
		must(t, os.Chmod(dir, 0o555))
	}
	tests := []struct {
		name         string
		setup        func(t *testing.T) (root, path, checked string)
		wantErr      bool
		wantMsg      string
		wantNotExist bool
		wantPerm     fs.FileMode
	}{
		{
			name: "a read-only directory gains the mode",
			setup: func(t *testing.T) (string, string, string) {
				root := t.TempDir()
				dir := filepath.Join(root, "ro")
				roDir(t, dir)
				return root, dir, dir
			},
			wantPerm: 0o755,
		},
		{
			name: "a link out of the root is refused and its target keeps its mode",
			setup: func(t *testing.T) (string, string, string) {
				root, target := t.TempDir(), filepath.Join(t.TempDir(), "target")
				roDir(t, target)
				link := filepath.Join(root, "link")
				must(t, os.Symlink(target, link))
				return root, link, target
			},
			wantErr:  true,
			wantMsg:  "escapes",
			wantPerm: 0o555,
		},
		{
			name: "a regular file is refused and keeps its mode",
			setup: func(t *testing.T) (string, string, string) {
				root := t.TempDir()
				file := filepath.Join(root, "file")
				must(t, os.WriteFile(file, []byte("x"), 0o644))
				must(t, os.Chmod(file, 0o644))
				return root, file, file
			},
			wantErr:  true,
			wantMsg:  "is no longer a directory",
			wantPerm: 0o644,
		},
		{
			name: "a root that does not exist",
			setup: func(t *testing.T) (string, string, string) {
				root := filepath.Join(t.TempDir(), "missing")
				return root, filepath.Join(root, "dir"), ""
			},
			wantErr:      true,
			wantNotExist: true,
		},
		{
			name: "a relative path under an absolute root",
			setup: func(t *testing.T) (string, string, string) {
				return t.TempDir(), filepath.Join("rel", "dir"), ""
			},
			wantErr: true,
			wantMsg: "Rel: can't make",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, path, checked := tc.setup(t)
			err := chmodDirUnder(root, path, 0o755)
			if (err != nil) != tc.wantErr {
				t.Errorf("chmodDirUnder = %v, want an error: %t", err, tc.wantErr)
			}
			if tc.wantMsg != "" && (err == nil || !strings.Contains(err.Error(), tc.wantMsg)) {
				t.Errorf("chmodDirUnder = %v, want it to contain %q", err, tc.wantMsg)
			}
			if tc.wantNotExist && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("chmodDirUnder = %v, want a not-exist error", err)
			}
			if tc.wantPerm == 0 {
				return
			}
			info, err := os.Stat(checked)
			if err != nil {
				t.Fatalf("stat %s: %v", checked, err)
			}
			if info.Mode().Perm() != tc.wantPerm {
				t.Errorf("%s mode = %v, want %v", checked, info.Mode().Perm(), tc.wantPerm)
			}
		})
	}
}

// TestGreenSweepRemovesItsOwnLogDir: a GREEN run that made its own directory
// prunes the old ones in TMPDIR first, then removes its directory once the last
// summary line is printed.
func TestGreenSweepRemovesItsOwnLogDir(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.ownLogDir, r.tmpDir = true, "/var/tmp"
	r.shellOut, r.shellCode = shellLine("GREEN"), 0
	code, stdout, stderr := r.run("shell")
	if code != 0 || !strings.Contains(stdout, "shell GREEN") {
		t.Fatalf("code %d, stdout %q, stderr %q, want a GREEN exit 0", code, stdout, stderr)
	}
	if !reflect.DeepEqual(r.prunes, []string{"/var/tmp"}) {
		t.Errorf("pruned %q, want the TMPDIR the run made its directory in", r.prunes)
	}
	if !reflect.DeepEqual(r.removals, []string{r.logDir}) {
		t.Errorf("removed %q, want just the run's own log directory %q", r.removals, r.logDir)
	}
	line, removed := -1, -1
	for i, e := range r.events {
		switch e {
		case "removed " + r.logDir:
			removed = i
		default:
			if strings.HasPrefix(e, "line: ") {
				line = i
			}
		}
	}
	if line < 0 || removed < line {
		t.Errorf("events = %q, want the removal after the last summary line", r.events)
	}
}

// TestRedSweepKeepsIt: a RED run keeps its own log directory, the only copy of
// its per-package logs, and still prunes the old ones.
func TestRedSweepKeepsIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.ownLogDir = true
	r.shellOut, r.shellCode = shellLine("RED"), 1
	code, stdout, stderr := r.run("shell")
	if code != 1 || !strings.Contains(stdout, "shell RED") {
		t.Fatalf("code %d, stdout %q, stderr %q, want a RED exit 1", code, stdout, stderr)
	}
	if len(r.removals) != 0 {
		t.Errorf("removed %q, want a RED run to keep its log directory", r.removals)
	}
	if !reflect.DeepEqual(r.prunes, []string{DefaultTempDir}) {
		t.Errorf("pruned %q, want the default TMPDIR pruned either way", r.prunes)
	}
}

// TestNamedLogDirIsNeverRemoved: a run that took its directory from
// TIER_SWEEP_LOGDIR never removes it, and never prunes a directory of the
// caller's.
func TestNamedLogDirIsNeverRemoved(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.shellOut, r.shellCode = shellLine("GREEN"), 0
	if code, stdout, stderr := r.run("shell"); code != 0 || !strings.Contains(stdout, "shell GREEN") {
		t.Fatalf("code %d, stdout %q, stderr %q, want a GREEN exit 0", code, stdout, stderr)
	}
	if len(r.removals) != 0 {
		t.Errorf("removed %q, want a named log directory kept", r.removals)
	}
	if len(r.prunes) != 0 {
		t.Errorf("pruned in %q, want a named log directory's parent left alone", r.prunes)
	}
}

// TestCurrentLogDirIsNeverPruned: the run's own log directory is held back by
// name, not by its age, so it is never a prune candidate even when its mtime is
// old, and a RED run that keeps it never sees it go.
func TestCurrentLogDirIsNeverPruned(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.ownLogDir = true
	r.logDir = filepath.Join(t.TempDir(), "tier-sweep.current")
	r.tmpDir = filepath.Dir(r.logDir)
	if err := os.MkdirAll(r.logDir, 0o755); err != nil {
		t.Fatalf("make the run's log directory: %v", err)
	}
	oldSibling := filepath.Join(r.tmpDir, "tier-sweep.old")
	r.listings = map[string][]fs.DirEntry{
		r.tmpDir: {
			fs.FileInfoToDirEntry(dirInfo("tier-sweep.current", 4096, pruneOld)),
			fs.FileInfoToDirEntry(dirInfo("tier-sweep.old", 4096, pruneOld)),
		},
	}
	r.infos = map[string]fs.FileInfo{
		r.logDir:   dirInfo("tier-sweep.current", 4096, pruneOld),
		oldSibling: dirInfo("tier-sweep.old", 4096, pruneOld),
	}
	r.shellOut, r.shellCode = shellLine("RED"), 1
	code, stdout, stderr := r.run("shell")
	if code != 1 || !strings.Contains(stdout, "shell RED") {
		t.Fatalf("code %d, stdout %q, stderr %q, want a RED exit 1", code, stdout, stderr)
	}
	if want := []string{oldSibling}; !reflect.DeepEqual(r.removals, want) {
		t.Errorf("removed %q, want only the old sibling %q: the run's own %q is never pruned", r.removals, want, r.logDir)
	}
}

// TestHostWithoutCleanupCallsIsLeftAlone: a host that wires no ReadDir, Lstat or
// RemoveAll gets no prune and no removal, because Run fills no os default for
// them; one stderr line says the cleanup was skipped and changes no verdict.
func TestHostWithoutCleanupCallsIsLeftAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.ownLogDir = true
	r.noCleanupSlots = true
	// A directory of this test's own, so a future default to the real os calls
	// would see an empty listing instead of the host's TMPDIR.
	r.tmpDir = t.TempDir()
	r.shellOut, r.shellCode = shellLine("GREEN"), 0
	code, stdout, stderr := r.run("shell")
	if code != 0 || stdout != shellLine("GREEN") {
		t.Fatalf("code %d, stdout %q, stderr %q, want the GREEN line and exit 0", code, stdout, stderr)
	}
	if len(r.prunes) != 0 || len(r.removals) != 0 {
		t.Errorf("pruned %q and removed %q, want a host with no cleanup calls left alone", r.prunes, r.removals)
	}
	if got := strings.Count(stderr, "\n"); got != 1 {
		t.Fatalf("stderr = %q, want exactly one line", stderr)
	}
	if !strings.Contains(stderr, "cleanup skipped") || !strings.Contains(stderr, sweepGoesOn) {
		t.Errorf("stderr = %q, want it to name the skipped cleanup and say the sweep goes on", stderr)
	}
}

// TestPruneFailureIsNotAVerdict: a prune or removal failure leaves the verdicts
// and the exit code unchanged and prints one stderr line for the failure, beside
// the line of each directory the prune did remove.
func TestPruneFailureIsNotAVerdict(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(r *rig)
		// wantErr is a fragment of the one failure line; <logDir> is replaced
		// by the rig's own log directory.
		wantErr string
		// wantWhole asserts that line whole, prefix and suffix included.
		wantWhole bool
		// wantPruned is a directory the prune removed before the failure; it
		// keeps its own line, so the stderr has one more line than wantErr's.
		wantPruned string
	}{
		{
			name: "the directory listing fails",
			setup: func(r *rig) {
				r.readErr = errors.New("permission denied")
			},
			wantErr: "prune /tmp: permission denied",
		},
		{
			name: "an old directory cannot be deleted",
			setup: func(r *rig) {
				r.listings = map[string][]fs.DirEntry{
					"/tmp": {fs.FileInfoToDirEntry(dirInfo("tier-sweep.old", 4096, pruneOld))},
				}
				r.infos = map[string]fs.FileInfo{"/tmp/tier-sweep.old": dirInfo("tier-sweep.old", 4096, pruneOld)}
				r.removeErrs = map[string]error{"/tmp/tier-sweep.old": errors.New("busy")}
			},
			wantErr: "prune /tmp: 1 of 1 could not be removed, first: busy",
		},
		{
			name: "one old directory fails beside one that does not",
			setup: func(r *rig) {
				r.listings = map[string][]fs.DirEntry{
					"/tmp": {
						fs.FileInfoToDirEntry(dirInfo("tier-sweep.aaa", 4096, pruneOld)),
						fs.FileInfoToDirEntry(dirInfo("tier-sweep.bbb", 4096, pruneOld)),
					},
				}
				r.infos = map[string]fs.FileInfo{
					"/tmp/tier-sweep.aaa": dirInfo("tier-sweep.aaa", 4096, pruneOld),
					"/tmp/tier-sweep.bbb": dirInfo("tier-sweep.bbb", 4096, pruneOld),
				}
				r.removeErrs = map[string]error{"/tmp/tier-sweep.aaa": errors.New("busy")}
			},
			wantErr:    "prune /tmp: 1 of 2 could not be removed, first: busy",
			wantPruned: "tier-sweep: pruned /tmp/tier-sweep.bbb",
		},
		{
			name: "the run's own directory cannot be deleted",
			setup: func(r *rig) {
				r.removeErrs = map[string]error{r.logDir: errors.New("busy")}
			},
			wantErr:   "remove <logDir>: busy",
			wantWhole: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			oneTagged(r.repo)
			r.ownLogDir = true
			if tc.setup != nil {
				tc.setup(r)
			}
			wantErr := strings.ReplaceAll(tc.wantErr, "<logDir>", r.logDir)
			greenLine := fmt.Sprintf("tier-sweep: race GREEN passed=2 failed=0 skipped=0 (logs %s) in 0s\n", r.logDir)
			code, stdout, stderr := r.run("race")
			if code != 0 || stdout != greenLine {
				t.Errorf("code %d, stdout %q, want the GREEN line and exit 0 unchanged", code, stdout)
			}
			// The race tier announces each package with a progress line; the
			// failure lines are the rest.
			var lines []string
			for _, l := range strings.Split(strings.TrimSuffix(stderr, "\n"), "\n") {
				if !strings.HasPrefix(l, Name+": race ") || !strings.HasSuffix(l, " ...") {
					lines = append(lines, l)
				}
			}
			failure := strings.Join(lines, "\n") + "\n"
			wantLines := 1
			if tc.wantPruned != "" {
				wantLines = 2
				if !strings.Contains(failure, tc.wantPruned) {
					t.Errorf("stderr = %q, want it to name the directory that was pruned %q", stderr, tc.wantPruned)
				}
			}
			if len(lines) != wantLines {
				t.Fatalf("stderr = %q, want exactly %d failure line(s)", stderr, wantLines)
			}
			if tc.wantWhole {
				if want := fmt.Sprintf("%s: %s (%s)\n", Name, wantErr, sweepGoesOn); failure != want {
					t.Errorf("failure lines = %q, want %q", failure, want)
				}
			} else if !strings.Contains(failure, wantErr) || !strings.Contains(failure, sweepGoesOn) {
				t.Errorf("stderr = %q, want it to name %q and say the sweep goes on", stderr, wantErr)
			}
		})
	}
}
