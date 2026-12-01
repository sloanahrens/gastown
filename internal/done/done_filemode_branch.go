package done

import (
	"io"
	"os"

	"github.com/steveyegge/gastown/internal/builtbinary"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/style"
)

// CheckFileModeBranch refuses a branch that adds a throwaway file or a built
// executable to baseRef. It runs the two reports checkBranchForSubmit runs, in
// that order, and returns the first refusal. allowThrowawayPaths skips both.
func CheckFileModeBranch(g *git.Git, baseRef string, allowThrowawayPaths bool) error {
	return checkFileModeBranch(os.Stderr, g, baseRef, allowThrowawayPaths, reportThrowawayPaths, reportBuiltBinaries)
}

// checkFileModeBranch takes the reports and the warning writer as values, so a
// unit test starts no git process.
func checkFileModeBranch(warn io.Writer, g *git.Git, baseRef string, allow bool,
	throwaway func(*git.Git, string) error, binaries func(builtbinary.Reader, string) error) error {
	if allow {
		style.FprintWarning(warn, "skipping throwaway-file and built-binary checks (--allow-throwaway-paths): the branch may add scratch files or an executable to %s", baseRef)
		return nil
	}
	if err := throwaway(g, baseRef); err != nil {
		return err
	}
	return binaries(g, baseRef)
}
