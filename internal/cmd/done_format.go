package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"go/format"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/git"
)

// refuseUnparsedGoFiles refuses a submission whose changed Go files do not parse
// or are not gofmt-formatted, before the push: a sandbox seat has no Go toolchain.
// Every changed file is read and formatted first, and only then written; a file
// that does not parse or read is not written. An unformatted refusal names each
// file's first differing line and writes it formatted into the worktree.
func refuseUnparsedGoFiles(g doneSeatGit, base string) error {
	changed, err := g.DiffNameOnly(base, "HEAD")
	if err != nil {
		return fmt.Errorf("cannot submit: listing the files changed over %s: %w", base, err)
	}
	var unformatted []string
	var formatted []formattedGoFile
	for _, p := range changed {
		elems := strings.Split(p, "/")
		if path.Ext(p) != ".go" || slices.Contains(elems, "testdata") || slices.Contains(elems, "vendor") {
			continue
		}
		src, err := g.ShowFileBytesAtRev("HEAD", p)
		if errors.Is(err, git.ErrNotAtRef) {
			continue
		}
		if err != nil {
			return fmt.Errorf("cannot submit: reading %s at HEAD: %w", p, err)
		}
		dst, err := format.Source(src)
		if err != nil {
			return fmt.Errorf("cannot submit: %s does not parse as Go: %w", p, err)
		}
		if !bytes.Equal(dst, src) {
			line, text := firstFormattedDiff(src, dst)
			unformatted = append(unformatted, fmt.Sprintf("%s line %d as gofmt formats it: %s", p, line, text))
			formatted = append(formatted, formattedGoFile{path: p, data: dst})
		}
	}
	if len(unformatted) > 0 {
		if err := writeFormatted(g.WorkDir(), formatted); err != nil {
			return fmt.Errorf("cannot submit: writing the gofmt-formatted files into the worktree: %w", err)
		}
		return fmt.Errorf("cannot submit: Go files are not gofmt-formatted, and gt done has formatted them in the worktree\nCommit them, then run gt done again\nFormatted: %s", strings.Join(unformatted, "\n"))
	}
	return nil
}

// formattedGoFile is a changed Go file's path and its gofmt-formatted bytes.
type formattedGoFile struct {
	path string
	data []byte
}

// writeFormatted writes each file through an os.Root, which refuses a name leaving
// workDir through a symlink at any component; each must be a regular file, mode kept.
func writeFormatted(workDir string, files []formattedGoFile) error {
	root, err := os.OpenRoot(workDir)
	if err != nil {
		return fmt.Errorf("opening the worktree for %s: %w", files[0].path, err)
	}
	defer func() { _ = root.Close() }()
	for _, f := range files {
		info, err := root.Lstat(f.path)
		if err == nil && info.Mode().IsRegular() {
			err = root.WriteFile(f.path, f.data, info.Mode().Perm())
		} else if err == nil {
			err = errors.New("not a regular file")
		}
		if err != nil {
			return fmt.Errorf("%s: %w", f.path, err)
		}
	}
	return nil
}

// firstFormattedDiff returns the 1-based line number of the first line where src
// and gofmt's dst differ, and that line as dst writes it, empty when dst has no
// such line.
func firstFormattedDiff(src, dst []byte) (int, string) {
	a, b := strings.Split(string(src), "\n"), strings.Split(string(dst), "\n")
	for i := 0; i < len(a) || i < len(b); i++ {
		if i < len(a) && i < len(b) && a[i] == b[i] {
			continue
		}
		if i < len(b) {
			return i + 1, b[i]
		}
		return i + 1, ""
	}
	return len(a), ""
}
