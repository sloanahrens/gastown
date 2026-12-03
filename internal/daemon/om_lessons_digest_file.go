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

// createOmLessonsDigestBead files the digest as one bead and returns its id.
// A digest that cannot be built creates nothing and returns its error as it
// came; a create the writer refuses is returned wrapped with the bead's title.
func (d *Daemon) createOmLessonsDigestBead(window string, proposals []omlessons.Proposal) (string, error) {
	opts, err := omLessonsDigestOptions(window, proposals)
	if err != nil {
		return "", err
	}
	bead, err := d.noticeBeads().Create(opts)
	if err != nil {
		return "", fmt.Errorf("om_lessons: filing the digest %q: %w", opts.Title, err)
	}
	return bead.ID, nil
}
