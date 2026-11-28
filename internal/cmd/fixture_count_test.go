//go:build fixturecount

package cmd

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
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
