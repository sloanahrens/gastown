package cmd

import (
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
)

// takeoverStatus names the status a taken-over bead returns to. A file-mode
// seat parks its escalated bead deferred, and the landing worker skips a
// deferred bead, so only deferred is rewritten: to hooked, the status the
// overseer sets by hand. Hooked, in_progress and open already let the bead
// land; pinned is a deliberate park and stays refused. An empty status answers
// false.
func takeoverStatus(current string) (string, bool) {
	if strings.TrimSpace(current) != string(beads.StatusDeferred) {
		return "", false
	}
	return string(beads.IssueStatusHooked), true
}
