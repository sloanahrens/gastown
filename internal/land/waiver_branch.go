package land

import (
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
)

// IsCrewBranch reports whether branch is "crew/" followed by a name.
func IsCrewBranch(branch string) bool {
	rest, ok := strings.CutPrefix(branch, "crew/")
	return ok && rest != ""
}

// WaiverHonoured reports whether the overseer's review of head counts on
// branch: it releases the .om.json hold and skips om only for a workflow
// change, which only a crew member's push can carry.
func WaiverHonoured(issue *beads.Issue, branch, head string) bool {
	return IsCrewBranch(branch) && OverseerReviewed(issue, head)
}
