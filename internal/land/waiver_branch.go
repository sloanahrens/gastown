package land

import (
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
)

// IsCrewBranch reports whether branch is "crew/" followed by a name (gt-g8tbab).
func IsCrewBranch(branch string) bool {
	rest, ok := strings.CutPrefix(branch, "crew/")
	return ok && rest != ""
}

// WaiverHonoured reports whether the overseer's review of head waives om for a
// landing from branch. A seat cannot push a crew/ branch, so only a crew
// member's landing can carry the waiver (gt-g8tbab).
func WaiverHonoured(issue *beads.Issue, branch, head string) bool {
	return IsCrewBranch(branch) && OverseerReviewed(issue, head)
}
