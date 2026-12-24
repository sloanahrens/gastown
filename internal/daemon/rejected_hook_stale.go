package daemon

import (
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// noChangesClosePrefix starts the close reason of a bead closed through the no-changes route (gt-wdbas4).
const noChangesClosePrefix = "no-changes: "

// noChangesClose reports whether issue is a closed no-changes bead, whatever its assignee.
func noChangesClose(issue *beads.Issue) bool {
	return issue != nil && strings.TrimSpace(issue.Status) == "closed" &&
		strings.HasPrefix(issue.CloseReason, noChangesClosePrefix)
}

// rejectedHookStale reports whether a hooked bead no longer belongs to a seat:
// open, unassigned and rework- or needs-overseer-labeled (gt-x9mfd1), or
// closed through the no-changes route (gt-isz1lu). A nil issue and any other
// closed bead are not stale.
func rejectedHookStale(issue *beads.Issue) bool {
	if issue == nil {
		return false
	}
	if noChangesClose(issue) {
		return true
	}
	if strings.TrimSpace(issue.Status) != "open" || strings.TrimSpace(issue.Assignee) != "" {
		return false
	}
	return beads.HasLabel(issue, land.LabelRework) || beads.HasLabel(issue, land.LabelNeedsOverseer)
}
