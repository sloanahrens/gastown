//go:build integration

package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// addedGit runs git in dir and fails the test with its output on error.
func addedGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

// addedWrite writes one file in dir, a binary's bytes exactly as given.
func addedWrite(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// addedBinary holds NUL and white space at both ends, so a trim anywhere shows.
const addedBinary = " \t\x00binary\x00 \n\n  "

// addedFilesRepo builds the history the AddedFiles tests read. On a branch
// off main, one commit adds bin.dat and a file whose name holds a space and
// a non-ASCII letter, a later commit deletes bin.dat, a third changes
// README.md, and a merge of an empty side commit adds merge-only.txt in the
// merge itself.
func addedFilesRepo(t *testing.T) string {
	t.Helper()
	dir := initTestRepo(t)
	addedGit(t, dir, "checkout", "-q", "-b", "feature")
	addedWrite(t, dir, "bin.dat", addedBinary)
	addedWrite(t, dir, "café notes.txt", "notes")
	addedGit(t, dir, "add", "-A")
	addedGit(t, dir, "commit", "-q", "-m", "add binary and notes")
	addedGit(t, dir, "rm", "-q", "bin.dat")
	addedGit(t, dir, "commit", "-q", "-m", "delete binary")
	addedWrite(t, dir, "README.md", "changed\n")
	addedGit(t, dir, "commit", "-q", "-am", "change readme")
	addedGit(t, dir, "checkout", "-q", "-b", "side", fixtureMainBranch)
	addedGit(t, dir, "commit", "-q", "--allow-empty", "-m", "side")
	addedGit(t, dir, "checkout", "-q", "feature")
	addedGit(t, dir, "merge", "-q", "--no-ff", "--no-commit", "side")
	addedWrite(t, dir, "merge-only.txt", "merged")
	addedGit(t, dir, "add", "-A")
	addedGit(t, dir, "commit", "-q", "-m", "merge side and add merge-only")
	return dir
}

// TestIntegrationAddedFiles: on a real repository the added-then-deleted
// binary, the oddly named file and the merge-only file are each listed once,
// and the modified README.md is not listed.
func TestIntegrationAddedFiles(t *testing.T) {
	t.Parallel()
	g := NewGit(addedFilesRepo(t))
	got, err := g.AddedFiles(fixtureMainBranch, "feature")
	if err != nil {
		t.Fatalf("AddedFiles: %v", err)
	}
	paths := make([]string, 0, len(got))
	for _, f := range got {
		paths = append(paths, f.Path)
	}
	slices.Sort(paths)
	want := []string{"bin.dat", "café notes.txt", "merge-only.txt"}
	if !slices.Equal(paths, want) {
		t.Errorf("AddedFiles paths = %q, want %q", paths, want)
	}
}

// TestIntegrationAddedFilesEmptyRange: a range with no commits lists nothing.
func TestIntegrationAddedFilesEmptyRange(t *testing.T) {
	t.Parallel()
	g := NewGit(addedFilesRepo(t))
	got, err := g.AddedFiles("feature", "feature")
	if err != nil {
		t.Fatalf("AddedFiles on an empty range: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("AddedFiles on an empty range = %v, want none", got)
	}
}

// TestIntegrationAddedFilesBlobBytes: the deleted binary's blob comes back byte for byte.
func TestIntegrationAddedFilesBlobBytes(t *testing.T) {
	t.Parallel()
	g := NewGit(addedFilesRepo(t))
	got, err := g.AddedFiles(fixtureMainBranch, "feature")
	if err != nil {
		t.Fatalf("AddedFiles: %v", err)
	}
	i := slices.IndexFunc(got, func(f AddedFile) bool { return f.Path == "bin.dat" })
	if i < 0 {
		t.Fatalf("AddedFiles lists no bin.dat: %v", got)
	}
	data, err := g.BlobBytes(got[i].Blob)
	if err != nil {
		t.Fatalf("BlobBytes: %v", err)
	}
	if string(data) != addedBinary {
		t.Errorf("BlobBytes = %q, want %q", data, addedBinary)
	}
}
