package land

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// ManifestPath is the repository's pin file the landing writes gate digests into (dv-2t4cs).
const ManifestPath = "ops/host/manifest.toml"

// ErrPinUnchanged refuses a manifest that already holds the pin digests: there is nothing to copy.
var ErrPinUnchanged = errors.New("manifest already holds the pin digests")

// PinGit is the git a pin commit is made through; *git.Git satisfies it.
type PinGit interface {
	Add(paths ...string) error
	CommitPaths(message string, paths ...string) error
	Rev(ref string) (string, error)
}

// WritePinCommit rewrites dir's ManifestPath [gt-apply] digests to d and
// commits only that path through g as message, returning the new commit's sha.
// It writes nothing when there is nothing to copy or the manifest cannot be
// rewritten, and restores the file when a later step fails.
func WritePinCommit(dir string, g PinGit, d PinDigests, message string) (string, error) {
	path := filepath.Join(dir, ManifestPath)
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", ManifestPath, err)
	}
	orig, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", ManifestPath, err)
	}
	rewritten, err := RewritePinLines(orig, d)
	if err != nil {
		return "", fmt.Errorf("rewrite %s: %w", ManifestPath, err)
	}
	if string(rewritten) == string(orig) {
		return "", fmt.Errorf("%w: %s", ErrPinUnchanged, ManifestPath)
	}
	mode := info.Mode().Perm()
	if err := atomicfile.WriteFile(path, rewritten, mode); err != nil {
		return "", fmt.Errorf("write %s: %w", ManifestPath, err)
	}
	if err := g.Add(ManifestPath); err != nil {
		return "", pinStepErr("add", path, orig, mode, err)
	}
	if err := g.CommitPaths(message, ManifestPath); err != nil {
		return "", pinStepErr("commit", path, orig, mode, err)
	}
	sha, err := g.Rev("HEAD")
	if err != nil {
		return "", pinStepErr("rev HEAD", path, orig, mode, err)
	}
	return sha, nil
}

// pinStepErr names the failed step and puts the original manifest back, joining any restore error.
func pinStepErr(step, path string, orig []byte, mode os.FileMode, cause error) error {
	return errors.Join(fmt.Errorf("%s %s: %w", step, ManifestPath, cause), atomicfile.WriteFile(path, orig, mode))
}
