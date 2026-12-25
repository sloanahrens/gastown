package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"go/format"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/git"
)

// refuseUnparsedGoFiles refuses a submission whose changed Go files do not parse
// or are not gofmt-formatted, before the push: a sandbox seat has no Go toolchain.
// Each file is read at HEAD. An unformatted refusal names each file, its first
// differing line and that line as gofmt writes it, and writes it formatted into
// the worktree; a file that does not parse is not written.
func refuseUnparsedGoFiles(g doneSeatGit, base string) error {
	changed, err := g.DiffNameOnly(base, "HEAD")
	if err != nil {
		return fmt.Errorf("cannot submit: listing the files changed over %s: %w", base, err)
	}
	var unformatted []string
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
			if err := writeFormatted(g.WorkDir(), p, dst); err != nil {
				return fmt.Errorf("cannot submit: writing the gofmt-formatted %s into the worktree: %w", p, err)
			}
			line, text := firstFormattedDiff(src, dst)
			unformatted = append(unformatted, fmt.Sprintf("%s line %d as gofmt formats it: %s", p, line, text))
		}
	}
	if len(unformatted) > 0 {
		return fmt.Errorf("cannot submit: Go files are not gofmt-formatted, and gt done has formatted them in the worktree\nCommit them, then run gt done again\nFormatted: %s", strings.Join(unformatted, "\n"))
	}
	return nil
}

// writeFormatted overwrites the regular file at p in workDir, keeping its mode; a
// missing file or a symlink is an error, so nothing is created outside the worktree.
func writeFormatted(workDir, p string, formatted []byte) error {
	file := filepath.Join(workDir, p)
	info, err := os.Lstat(file)
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	if err != nil {
		return err
	}
	return os.WriteFile(file, formatted, info.Mode().Perm())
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
