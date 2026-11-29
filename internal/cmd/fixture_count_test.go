//go:build fixturecount

package cmd

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// countTree measures one fixture tree: the regular files and directories below
// root and the total size of those files. It skips symbolic links rather than
// following them, and an entry it cannot read fails the walk instead of
// shrinking the count.
func countTree(root string) (files, dirs int, bytes int64, err error) {
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			dirs++
		case info.Mode().IsRegular():
			files++
			bytes += info.Size()
		}
		return nil
	})
	return files, dirs, bytes, err
}

// TestCountTree checks the three counts countTree reports for a fixture tree:
// a tiny tree with two directories, three files and one symlink, and a root
// that does not exist.
func TestCountTree(t *testing.T) {
	t.Parallel()

	t.Run("tree", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "a"), 0o755); err != nil {
			t.Fatalf("mkdir a: %v", err)
		}
		if err := os.Mkdir(filepath.Join(root, "b"), 0o755); err != nil {
			t.Fatalf("mkdir b: %v", err)
		}
		writeFile(t, filepath.Join(root, "a", "one.txt"), "hello")
		writeFile(t, filepath.Join(root, "b", "two.txt"), "fixtures")
		writeFile(t, filepath.Join(root, "b", "three.txt"), "count the tree")
		if err := os.Symlink(filepath.Join(root, "a"), filepath.Join(root, "link")); err != nil {
			t.Fatalf("symlink: %v", err)
		}

		files, dirs, bytes, err := countTree(root)
		if err != nil {
			t.Fatalf("countTree(%q): %v", root, err)
		}
		wantBytes := int64(len("hello") + len("fixtures") + len("count the tree"))
		if files != 3 || dirs != 2 || bytes != wantBytes {
			t.Errorf("countTree = %d files, %d dirs, %d bytes; want 3 files, 2 dirs, %d bytes",
				files, dirs, bytes, wantBytes)
		}
	})

	t.Run("missing path", func(t *testing.T) {
		t.Parallel()
		if _, _, _, err := countTree(filepath.Join(t.TempDir(), "absent")); err == nil {
			t.Fatal("countTree on a path that does not exist = nil error, want the walk error")
		}
	})
}

// TestFixtureCount reports what one fixture builder costs to materialise and
// remove: the tree countTree measures, the build time and the removal time.
// Each row builds once into the t.TempDir() the builder makes for itself, then
// removes that tree. The callers literal is the number of the builder's call
// sites in internal/cmd as the row's bead measured them: git grep -o
// 'fakeModule(t,' or git grep -o 'newPolecatTestTown(t)'.
func TestFixtureCount(t *testing.T) {
	rows := []struct {
		name    string
		build   func(t *testing.T) string
		callers int
	}{
		{
			name:    "fakeModule",
			build:   func(t *testing.T) string { return fakeModule(t, "gastown/refinery/rig") },
			callers: 70,
		},
		{name: "newPolecatTestTown", build: func(t *testing.T) string { return newPolecatTestTown(t).root }, callers: 31},
	}
	for _, row := range rows {
		buildStart := time.Now()
		root := row.build(t)
		buildMS := time.Since(buildStart).Milliseconds()

		files, dirs, bytes, err := countTree(root)
		if err != nil {
			t.Fatalf("%s: countTree(%q): %v", row.name, root, err)
		}
		if files == 0 || dirs == 0 {
			t.Fatalf("%s: built %q with %d files and %d dirs; want a populated tree",
				row.name, root, files, dirs)
		}

		removeStart := time.Now()
		if err := os.RemoveAll(root); err != nil {
			t.Fatalf("%s: remove %q: %v", row.name, root, err)
		}
		removeMS := time.Since(removeStart).Milliseconds()

		t.Logf("%s: files=%d dirs=%d bytes=%d build=%dms remove=%dms callers=%d",
			row.name, files, dirs, bytes, buildMS, removeMS, row.callers)
	}
}
