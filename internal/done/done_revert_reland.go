package done

import (
	"fmt"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/git"
)

// relandedMerges splits the merges a branch undoes into kept (still refused) and
// relanded (a revert naming bead): undoing that revert restores the bead's own work.
// reverted is the target's history only (DetectRevertedMergesFrom lists commits of
// the target), so a subject written on a branch commit is never read here.
func relandedMerges(g revertReportGit, reverted []git.RevertedMerge, bead string) (kept, relanded []git.RevertedMerge) {
	for _, f := range reverted {
		if subject, err := g.CommitSubject(f.Commit); err == nil && isRevertNaming(subject, bead) {
			relanded = append(relanded, f)
		} else {
			kept = append(kept, f)
		}
	}
	return kept, relanded
}

// isRevertNaming reports whether subject is a revert naming bead as a whole token.
func isRevertNaming(subject, bead string) bool {
	s := strings.ToLower(strings.TrimSpace(subject))
	id := strings.ToLower(strings.TrimSpace(bead))
	if id == "" || !(strings.HasPrefix(s, "revert:") || strings.HasPrefix(s, `revert "`)) {
		return false
	}
	tokens := strings.FieldsFunc(s, func(r rune) bool {
		return !(r == '-' || r == '_' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	})
	return slices.Contains(tokens, id)
}

// relandingLine is the line revertedMergesReport prints for a re-landed merge.
func relandingLine(g revertReportGit, f git.RevertedMerge, bead string) string {
	return fmt.Sprintf("  re-landing %s %s (names %s)\n", ShortSHA(f.Commit), commitSubjectOrUnavailable(g, f.Commit), bead)
}
