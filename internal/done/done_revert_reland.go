package done

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/revertwaiver"
)

// relandedMerges splits the merges a branch undoes into kept (still refused) and
// relanded, by the re-landing rule in revertwaiver.Reland, reading the subjects
// and ancestry from g.
func relandedMerges(g revertReportGit, reverted []git.RevertedMerge, bead, target string) (kept, relanded []git.RevertedMerge) {
	return revertwaiver.Reland(reverted, bead, target, g.CommitSubject, g.IsAncestor)
}

// relandingLine is the line revertedMergesReport prints for a re-landed merge.
func relandingLine(g revertReportGit, f git.RevertedMerge, bead string) string {
	return fmt.Sprintf("  re-landing %s %s (names %s)\n", ShortSHA(f.Commit), commitSubjectOrUnavailable(g, f.Commit), bead)
}
