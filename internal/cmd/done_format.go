package cmd

import (
	"errors"
	"fmt"
	"go/format"
	"path"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/git"
)

// refuseUnparsedGoFiles refuses a submission whose changed Go files do not parse,
// before the push: a sandbox seat has no Go toolchain. Each file is read at HEAD.
func refuseUnparsedGoFiles(g doneSeatGit, base string) error {
	changed, err := g.DiffNameOnly(base, "HEAD")
	if err != nil {
		return fmt.Errorf("cannot submit: listing the files changed over %s: %w", base, err)
	}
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
		if _, err := format.Source(src); err != nil {
			return fmt.Errorf("cannot submit: %s does not parse as Go: %w", p, err)
		}
	}
	return nil
}
