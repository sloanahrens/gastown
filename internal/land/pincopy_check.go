package land

import (
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/git"
)

// PinCopyGit joins the git reads the pin copy makes with the ResetHard its
// later steps need; *git.Git satisfies it.
type PinCopyGit interface {
	PinGit
	PinVerifyGit
	PinDiffer
	PinGrepper
	ResetHard(ref string) error
}

var _ PinCopyGit = (*git.Git)(nil)

// PinCopy holds the pin copy's inputs: the landing worktree (Dir), the target
// tip and the gate's merge commit (Base, Merged), the trust paths, the bead,
// and the git seam.
type PinCopy struct {
	Dir        string
	Base       string
	Merged     string
	TrustPaths []string
	Bead       string
	Git        PinCopyGit
}

// PinCopyPlan is the digests already pinned (Old) and the gate's (New).
type PinCopyPlan struct {
	Old PinDigests
	New PinDigests
}

// CheckPinCopy reads the digests the gate printed and checks every condition
// that makes copying them into the pin file safe, writing nothing: each step
// refuses before the next runs. Errors name the step and never quote the
// candidate's gate tail or a file's content.
func CheckPinCopy(p PinCopy, gateTail string) (PinCopyPlan, error) {
	newD, err := ParsePinDigests(gateTail)
	if err != nil {
		return PinCopyPlan{}, fmt.Errorf("pin copy: parse the gate's PIN-DIGESTS line: %s", pinParseCause(err))
	}
	if err := PinInputsUntouched(p.Git, p.Base, p.Merged, p.TrustPaths); err != nil {
		return PinCopyPlan{}, fmt.Errorf("pin copy: check trusted pin inputs are untouched: %w", err)
	}
	raw, err := p.Git.ShowFileBytesAtRev(p.Merged, ManifestPath)
	if err != nil {
		return PinCopyPlan{}, fmt.Errorf("pin copy: read %s at %s: %w", ManifestPath, p.Merged, err)
	}
	oldD, err := ReadPinLines(raw)
	if err != nil {
		return PinCopyPlan{}, fmt.Errorf("pin copy: read the pin's digests at %s: %w", p.Merged, err)
	}
	if oldD == newD {
		return PinCopyPlan{}, fmt.Errorf("pin copy: the gate's digests equal the ones pinned at %s; nothing to copy", p.Merged)
	}
	if err := DigestsOnlyInPin(p.Git, p.Merged, oldD.AMD64, oldD.ARM64, newD.AMD64, newD.ARM64); err != nil {
		return PinCopyPlan{}, fmt.Errorf("pin copy: check the digests appear only in %s: %w", ManifestPath, err)
	}
	return PinCopyPlan{Old: oldD, New: newD}, nil
}

// pinParseCause drops the gate line ParsePinDigests quotes: the candidate's
// tail never goes into this check's error.
func pinParseCause(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, ": \""); i >= 0 {
		return msg[:i]
	}
	return msg
}
