package revertwaiver

import (
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/git"
)

// Reland splits the merges a branch undoes into kept (still refused) and relanded.
// A commit is re-landing only when its subject, trimmed and lowercased, starts with
// "revert:" or `revert "`, names bead as a whole token, and isAncestor(commit, target)
// is true. A revert authored on the branch is not an ancestor of target, so it waives
// nothing; every other entry, including one whose read errs, stays kept.
func Reland(reverted []git.RevertedMerge, bead, target string, subject func(commit string) (string, error), isAncestor func(ancestor, descendant string) (bool, error)) (kept, relanded []git.RevertedMerge) {
	for _, f := range reverted {
		if s, err := subject(f.Commit); err == nil && isRevertNaming(s, bead) {
			if onTarget, err := isAncestor(f.Commit, target); err == nil && onTarget {
				relanded = append(relanded, f)
				continue
			}
		}
		kept = append(kept, f)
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
	return slices.Contains(strings.FieldsFunc(s, func(r rune) bool {
		return !(r == '-' || r == '_' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	}), id)
}
