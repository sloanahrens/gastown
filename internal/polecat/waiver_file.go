package polecat

import (
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/revertwaiver"
)

// waiverFileFor builds the deletes-by-spec waiver file a file-mode seat reads
// from its work bead (gt-btubsc). The label alone waives nothing; the
// description is the second half of the claim (gt-b8f9z).
func waiverFileFor(issue *beads.Issue) []byte {
	if issue == nil || !beads.HasLabel(issue, revertwaiver.Label) {
		return nil
	}
	if strings.TrimSpace(issue.Description) == "" {
		return nil
	}
	return []byte(issue.Description)
}
