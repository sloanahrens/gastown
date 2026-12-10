package done

import (
	"fmt"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/git"
)

// relandedMerges splits the merges a branch undoes into kept (still refused) and
// relanded: undoing a revert restores the work the revert removed, so it is a
// re-landing of that work, not a revert of it. An undone commit is re-landing
// only when all three hold:
//
//  1. its subject, trimmed and lowercased, starts with "revert:" or `revert "`;
//  2. the subject names bead as a whole token, bounded by a character outside
//     letters, digits, '-' and '_' or by an end of the subject;
//  3. it is an ancestor of target, asked of git and never inferred.
//
// Everything else stays kept, so it is still refused: an unreadable subject, an
// empty bead, a subject naming another bead or only part of this one, an
// ancestry error, and an ancestry answer of no. A revert authored on the branch
// is never an ancestor of target, so it waives nothing.
func relandedMerges(g revertReportGit, reverted []git.RevertedMerge, bead, target string) (kept, relanded []git.RevertedMerge) {
	for _, f := range reverted {
		subject, err := g.CommitSubject(f.Commit)
		if err != nil || !isRevertNaming(subject, bead) {
			kept = append(kept, f)
			continue
		}
		onTarget, err := g.IsAncestor(f.Commit, target)
		if err != nil || !onTarget {
			kept = append(kept, f)
			continue
		}
		relanded = append(relanded, f)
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
