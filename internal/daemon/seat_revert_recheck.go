package daemon

import (
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/revertwaiver"
)

// seatRevertGit is the git the recheck reads; daemonGit holds both methods.
type seatRevertGit interface {
	CommitSubject(rev string) (string, error)
	IsAncestor(ancestor, descendant string) (bool, error)
}

// seatRevertRecheck judges a file-mode seat's branch against the bead the host
// holds (gt-btubsc). A detection error refuses: a check that cannot run is not clean.
// A revert on target that names the bead is re-landed and not judged (gt-dkufgx).
// A bounded scan's Note goes to logNote; it never changes the answer (gt-nsdfjq).
func seatRevertRecheck(detect func() (git.RevertReport, error), issue *beads.Issue, g seatRevertGit, target string, logNote func(note string)) string {
	report, err := detect()
	if err != nil {
		return fmt.Sprintf("the revert check could not run, so the branch is refused: %v", err)
	}
	if report.Note != "" {
		logNote(report.Note)
	}
	bead := ""
	if issue != nil {
		bead = issue.ID
	}
	kept, _ := revertwaiver.Reland(report.Reverted, bead, target, g.CommitSubject, g.IsAncestor)
	if _, waived := revertwaiver.Note(issue, kept); waived || len(kept) == 0 {
		return ""
	}
	// Only a labeled bead waives anything, and then only the paths it names.
	refused, _ := revertwaiver.Paths(kept, "")
	if issue != nil && beads.HasLabel(issue, revertwaiver.Label) {
		_, refused = revertwaiver.Paths(kept, issue.Description)
	}
	return fmt.Sprintf("submitted branch reverts merged work the bead does not waive, across %d path(s): %s",
		len(refused), strings.Join(refused, ", "))
}
