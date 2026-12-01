package done

import (
	"fmt"
	"io"
	"os"

	"github.com/steveyegge/gastown/internal/builtbinary"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/style"
)

// CheckFileModeBranch refuses a branch that undoes work merged to baseRef, adds a
// throwaway file or adds a built executable to it. It runs the revert report
// first, then the two reports checkBranchForSubmit runs, in that order, and
// returns the first refusal. allowThrowawayPaths skips the two file reports
// only: the revert report always runs.
func CheckFileModeBranch(g *git.Git, baseRef string, allowThrowawayPaths bool) error {
	revert := func() error {
		return fileModeRevertCheck(g, func() (git.RevertReport, error) {
			return git.DetectRevertedMerges(g, baseRef, "HEAD")
		}, baseRef)
	}
	return checkFileModeBranch(os.Stderr, g, baseRef, allowThrowawayPaths, revert, reportThrowawayPaths, reportBuiltBinaries)
}

// fileModeRevertCheck is the revert report for a seat with no source bead. Its
// refusal says to escalate: there is no bead to record a deletes-by-spec waiver on.
func fileModeRevertCheck(g revertReportGit, detect func() (git.RevertReport, error), baseRef string) error {
	if err := reportRevertedMergesWith(g, detect, baseRef); err != nil {
		return fmt.Errorf("%w\nIf the task asks for this deletion, gt escalate: a file-mode seat has no bead to record a deletes-by-spec waiver on.", err)
	}
	return nil
}

// checkFileModeBranch takes the revert report, the reports and the warning writer
// as values, so a unit test starts no git process. The revert report runs first,
// and allow skips only the two file reports.
func checkFileModeBranch(warn io.Writer, g *git.Git, baseRef string, allow bool, revert func() error,
	throwaway func(*git.Git, string) error, binaries func(builtbinary.Reader, string) error) error {
	if err := revert(); err != nil {
		return err
	}
	if allow {
		style.FprintWarning(warn, "skipping throwaway-file and built-binary checks (--allow-throwaway-paths): the branch may add scratch files or an executable to %s", baseRef)
		return nil
	}
	if err := throwaway(g, baseRef); err != nil {
		return err
	}
	return binaries(g, baseRef)
}
