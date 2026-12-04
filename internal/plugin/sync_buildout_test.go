package plugin

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// TestCarryBuildOutputs drives copyDir, the swap that calls carryBuildOutputs,
// over a source plugin and a runtime copy. Each row is one case; the refusals
// each assert the error copyDir returns and that the runtime copy is untouched.
func TestCarryBuildOutputs(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name    string
		src     map[string]string
		dst     map[string]string
		setup   func(t *testing.T, dstDir string)
		wantErr bool
		want    map[string]string // files under the plugin dir after the sync
		absent  []string          // paths that must not exist after the sync
	}{
		{
			name: "KeepsRuntimeBuilds",
			src:  map[string]string{"plugin.md": "new"},
			dst: map[string]string{
				"plugin.md":         "old",
				"bin/p":             "shipped",
				"bin/linux-arm64/p": "arm",
			},
			want: map[string]string{"plugin.md": "new", "bin/p": "shipped", "bin/linux-arm64/p": "arm"},
		},
		{
			name: "SourceWins",
			src:  map[string]string{"plugin.md": "new", "bin/p": "rebuilt"},
			dst:  map[string]string{"plugin.md": "old", "bin/p": "shipped"},
			want: map[string]string{"bin/p": "rebuilt"},
		},
		{
			name:   "RuntimeFileOutsideBinNotCarried",
			src:    map[string]string{"plugin.md": "new"},
			dst:    map[string]string{"plugin.md": "old", "notes.txt": "hand edit"},
			absent: []string{"notes.txt"},
		},
		{
			name: "SymlinkUnderBinNotFollowedOrCopied",
			src:  map[string]string{"plugin.md": "new"},
			dst:  map[string]string{"plugin.md": "old"},
			setup: func(t *testing.T, dstDir string) {
				if err := os.MkdirAll(filepath.Join(dstDir, "bin"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../plugin.md", filepath.Join(dstDir, "bin", "link")); err != nil {
					t.Fatal(err)
				}
			},
			absent: []string{"bin/link"},
		},
		{
			name: "RuntimeBinSymlinkCarriesNothing",
			src:  map[string]string{"plugin.md": "new"},
			dst:  map[string]string{"plugin.md": "old"},
			setup: func(t *testing.T, dstDir string) {
				elsewhere := filepath.Join(t.TempDir(), "bin")
				writeTree(t, elsewhere, map[string]string{"p": "shipped"})
				if err := os.Symlink(elsewhere, filepath.Join(dstDir, "bin")); err != nil {
					t.Fatal(err)
				}
			},
			absent: []string{"bin"},
		},
		{
			name:   "RuntimeCopyWithoutBinSyncsAsBefore",
			src:    map[string]string{"plugin.md": "new", "lib/x": "y"},
			dst:    map[string]string{"plugin.md": "old"},
			want:   map[string]string{"plugin.md": "new", "lib/x": "y"},
			absent: []string{"bin"},
		},
		{
			name: "RuntimeCopyNotADirectory",
			src:  map[string]string{"plugin.md": "new"},
			setup: func(t *testing.T, dstDir string) {
				if err := os.WriteFile(dstDir, []byte("old"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: true,
		},
		{
			name:    "SourceBinNotADirectory",
			src:     map[string]string{"plugin.md": "new", "bin": "a file"},
			dst:     map[string]string{"plugin.md": "old", "bin/p": "shipped"},
			wantErr: true,
			want:    map[string]string{"plugin.md": "old", "bin/p": "shipped"},
		},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srcDir, dstDir := carryCase(t, tc.src, tc.dst)
			if tc.setup != nil {
				tc.setup(t, dstDir)
			}
			err := copyDir(srcDir, dstDir)
			if (err != nil) != tc.wantErr {
				t.Fatalf("copyDir error = %v, want error %v", err, tc.wantErr)
			}
			assertFiles(t, dstDir, tc.want)
			assertAbsent(t, dstDir, tc.absent...)
		})
	}
}

// carryCase writes a source plugin and a runtime copy under temp dirs and
// returns their paths. A nil map writes nothing, so the caller can make the
// runtime copy in its own shape.
func carryCase(t *testing.T, src, dst map[string]string) (srcDir, dstDir string) {
	t.Helper()
	srcDir = filepath.Join(t.TempDir(), "p")
	dstDir = filepath.Join(t.TempDir(), "p")
	writeTree(t, srcDir, src)
	writeTree(t, dstDir, dst)
	return srcDir, dstDir
}

// writeTree writes each slash-separated path under root with its content.
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// assertFiles checks that each wanted file under dir holds its bytes.
func assertFiles(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	for rel, body := range want {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("%s: %v", rel, err)
			continue
		}
		if string(got) != body {
			t.Errorf("%s = %q, want %q", rel, got, body)
		}
	}
}

// assertAbsent checks that nothing exists at each path under dir; a symlink
// counts as existing.
func assertAbsent(t *testing.T, dir string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		_, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel)))
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: Lstat = %v, want it absent", rel, err)
		}
	}
}

// failingFS is the runtime copy's file system with one directory whose listing
// fails, which no real directory does for root.
type failingFS struct {
	fs.FS
	dir string
	err error
}

func (f failingFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == f.dir {
		return nil, f.err
	}
	return fs.ReadDir(f.FS, name)
}

// TestCarryBuildOutputsSeams drives the carrier directly with a failing listing
// and a failing copy: each error return surfaces the injected error, whatever
// user runs the test.
func TestCarryBuildOutputsSeams(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	rows := []struct {
		name     string
		dst      map[string]string
		tmpFiles map[string]string // files already in the temp dir the carry fills
		fsys     func(dstDir string) fs.FS
		copy     func(from, to string) error
		wants    error // the error the carry must return; nil means any error
	}{
		{
			name: "ListingErrorFailsTheCarry",
			dst:  map[string]string{"bin/locked/p": "shipped"},
			fsys: func(dstDir string) fs.FS {
				return failingFS{FS: os.DirFS(dstDir), dir: "bin/locked", err: boom}
			},
			copy:  copyFile,
			wants: boom,
		},
		{
			name:  "CopyErrorFailsTheCarry",
			dst:   map[string]string{"bin/p": "shipped"},
			fsys:  func(dstDir string) fs.FS { return os.DirFS(dstDir) },
			copy:  func(string, string) error { return boom },
			wants: boom,
		},
		{
			name:     "TempParentNotADirectoryFailsTheCarry",
			dst:      map[string]string{"bin/p": "shipped"},
			tmpFiles: map[string]string{"bin": "a file where the carry needs a directory"},
			fsys:     func(dstDir string) fs.FS { return os.DirFS(dstDir) },
			copy:     copyFile,
		},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srcDir, dstDir := carryCase(t, map[string]string{"plugin.md": "new"}, tc.dst)
			tmp := t.TempDir()
			writeTree(t, tmp, tc.tmpFiles)
			c := buildCarrier{fsys: tc.fsys(dstDir), copyFile: tc.copy}
			err := c.carry(srcDir, dstDir, tmp)
			if err == nil || (tc.wants != nil && !errors.Is(err, tc.wants)) {
				t.Fatalf("carry error = %v, want %v", err, tc.wants)
			}
			assertFiles(t, dstDir, tc.dst)
		})
	}
}
