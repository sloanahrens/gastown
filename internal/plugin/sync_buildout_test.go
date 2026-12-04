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
		{
			name:    "UnreadableBuildFileFailsSync",
			src:     map[string]string{"plugin.md": "new"},
			dst:     map[string]string{"plugin.md": "old", "bin/p": "shipped"},
			setup:   func(t *testing.T, dstDir string) { lockPath(t, filepath.Join(dstDir, "bin", "p")) },
			wantErr: true,
			want:    map[string]string{"plugin.md": "old"},
		},
		{
			name:    "UnlistableBuildDirFailsSync",
			src:     map[string]string{"plugin.md": "new"},
			dst:     map[string]string{"plugin.md": "old", "bin/locked/p": "shipped"},
			setup:   func(t *testing.T, dstDir string) { lockPath(t, filepath.Join(dstDir, "bin", "locked")) },
			wantErr: true,
			want:    map[string]string{"plugin.md": "old"},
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

// lockPath drops p to mode 000 until the test ends, so the carry cannot read
// it. Root reads such a path anyway, so the test is skipped there.
func lockPath(t *testing.T, p string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 000 path, so the carry cannot fail on it")
	}
	if err := os.Chmod(p, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Error(err)
		}
	})
}
