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
// only. allowReverts skips the revert report only: the host judges the reverts
// against the live bead. taskDir is the seat's task directory, where the revert
// report reads the seat's deletes-by-spec waiver.
func CheckFileModeBranch(g *git.Git, baseRef string, allowThrowawayPaths, allowReverts bool, taskDir string) error {
	revert := func() error {
		return fileModeRevertCheck(g, func() (git.RevertReport, error) {
			return git.DetectRevertedMerges(g, baseRef, "HEAD")
		}, baseRef, taskDir)
	}
	return checkFileModeBranch(os.Stderr, g, baseRef, allowThrowawayPaths, allowReverts, revert, reportThrowawayPaths, reportBuiltBinaries)
}

// fileModeRevertCheck is the revert report for a seat with no source bead: it
// reads the seat's deletes-by-spec waiver from taskDir, and a waiver that names
// every reverted path lets the deletion through. Any other refused branch says
// to escalate, since only the bead's description can waive the deletion.
func fileModeRevertCheck(g revertReportGit, detect func() (git.RevertReport, error), baseRef, taskDir string) error {
	waive, err := readSeatWaiver(taskDir)
	if err != nil {
		return err
	}
	if _, err := revertedMergesReport(os.Stderr, g, detect, baseRef, waive); err != nil {
		return fmt.Errorf("%w\nIf the task asks for this deletion, gt escalate: the bead's description must name every deleted path.\n"+
			"If the bead was changed to allow this after your session started, run gt done --allow-reverts.", err)
	}
	return nil
}

// checkFileModeBranch takes the revert report, the reports and the warning writer
// as values, so a unit test starts no git process. The revert report runs first
// unless allowReverts skips it with a warning; allow skips only the two file reports.
func checkFileModeBranch(warn io.Writer, g *git.Git, baseRef string, allow, allowReverts bool, revert func() error,
	throwaway func(*git.Git, string) error, binaries func(builtbinary.Reader, string) error) error {
	if allowReverts {
		style.FprintWarning(warn, "skipping the seat revert report (--allow-reverts): the host judges the reverts against the bead as it is now")
	} else if err := revert(); err != nil {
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
