package land

import (
	"bytes"
	"fmt"

	"github.com/steveyegge/gastown/internal/git"
)

// PinVerifyGit is the git VerifyPinCommit reads through; *git.Git satisfies it.
type PinVerifyGit interface {
	Parents(commit string) ([]string, error)
	DiffNameOnly(base, head string) ([]string, error)
	ShowFileBytesAtRev(ref, path string) ([]byte, error)
}

var _ PinVerifyGit = (*git.Git)(nil)

// VerifyPinCommit returns nil only when pinHead is the pin commit the landing
// may make (dv-2t4cs, option A2): its only parent is merged, its only changed
// path is ManifestPath, and its ManifestPath is, byte for byte, merged's with
// the two digest lines set to d. It reads the committed objects, never what a
// writer says it wrote, so a candidate cannot weaken the check.
func VerifyPinCommit(g PinVerifyGit, merged, pinHead string, d PinDigests) error {
	parents, err := g.Parents(pinHead)
	if err != nil {
		return fmt.Errorf("read the parents of %s: %w", pinHead, err)
	}
	if len(parents) != 1 || parents[0] != merged {
		return fmt.Errorf("pin commit %s has parents %v; want exactly [%s]", pinHead, parents, merged)
	}
	changed, err := g.DiffNameOnly(merged, pinHead)
	if err != nil {
		return fmt.Errorf("diff %s against %s: %w", merged, pinHead, err)
	}
	if len(changed) != 1 || changed[0] != ManifestPath {
		return fmt.Errorf("pin commit %s changes %v; want exactly [%s]", pinHead, changed, ManifestPath)
	}
	mergedBytes, err := g.ShowFileBytesAtRev(merged, ManifestPath)
	if err != nil {
		return fmt.Errorf("read %s at %s: %w", ManifestPath, merged, err)
	}
	pinBytes, err := g.ShowFileBytesAtRev(pinHead, ManifestPath)
	if err != nil {
		return fmt.Errorf("read %s at %s: %w", ManifestPath, pinHead, err)
	}
	want, err := RewritePinLines(mergedBytes, d)
	if err != nil {
		return err
	}
	if !bytes.Equal(pinBytes, want) {
		return fmt.Errorf("%s at %s differs from %s at %s with the two digest lines set to the pin digests", ManifestPath, pinHead, ManifestPath, merged)
	}
	return nil
}
