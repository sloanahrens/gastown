package daemon

import (
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// rejectedHookStale reports whether a hooked bead is one a landing rejection
// handed back (gt-x9mfd1): open and unassigned with the rework or
// gt:needs-overseer label. A seat working the bead has it in progress or
// assigned to it, so it is not stale. A nil issue is not stale.
func rejectedHookStale(issue *beads.Issue) bool {
	if issue == nil || strings.TrimSpace(issue.Status) != "open" || strings.TrimSpace(issue.Assignee) != "" {
		return false
	}
	return beads.HasLabel(issue, land.LabelRework) || beads.HasLabel(issue, land.LabelNeedsOverseer)
}
