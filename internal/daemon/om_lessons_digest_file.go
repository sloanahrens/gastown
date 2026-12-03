package daemon

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/omlessons"
)

// omLessonsDigestOptions returns the digest bead's create options without
// touching any bead store, record or clock.
func omLessonsDigestOptions(window string, proposals []omlessons.Proposal) (beads.CreateOptions, error) {
	title, body, err := omLessonsDigest(proposals, window)
	if err != nil {
		return beads.CreateOptions{}, fmt.Errorf("om_lessons: building the digest: %w", err)
	}
	return beads.CreateOptions{
		Title:       title,
		Description: body,
		Labels:      []string{dispatch.OverseerOnlyLabel, omLessonsDecisionHoldLabel},
		Priority:    2,
		Actor:       daemonActor,
	}, nil
}
