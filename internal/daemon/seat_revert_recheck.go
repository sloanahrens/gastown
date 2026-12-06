package daemon

import (
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/revertwaiver"
)

// seatRevertRecheck judges a file-mode seat's branch against the bead the host
// holds (gt-btubsc). A detection error refuses: a check that cannot run is not clean.
func seatRevertRecheck(detect func() (git.RevertReport, error), issue *beads.Issue) string {
	report, err := detect()
	if err != nil {
		return fmt.Sprintf("the revert check could not run, so the branch is refused: %v", err)
	}
	if _, waived := revertwaiver.Note(issue, report.Reverted); waived || len(report.Reverted) == 0 {
		return ""
	}
	// Only a labeled bead waives anything, and then only the paths it names.
	refused, _ := revertwaiver.Paths(report.Reverted, "")
	if issue != nil && beads.HasLabel(issue, revertwaiver.Label) {
		_, refused = revertwaiver.Paths(report.Reverted, issue.Description)
	}
	return fmt.Sprintf("submitted branch reverts merged work the bead does not waive, across %d path(s): %s",
		len(refused), strings.Join(refused, ", "))
}
