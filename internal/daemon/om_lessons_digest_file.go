package daemon

import (
	"errors"
	"fmt"
	"strings"
	"time"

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

// omLessonsDigestKey is the marker the filed-classes record uses for the week's
// digest; class ids never start with an underscore, so it cannot collide with one.
const omLessonsDigestKey = "_digest"

// omLessonsDigestWeek reads the town root, the ISO week of at, the classes that
// week already filed, and whether the record holds the digest key. It reads
// only, and a load error is returned rather than read as an empty record, which
// would file the week's digest a second time.
func (d *Daemon) omLessonsDigestWeek(at time.Time) (townRoot, week string, filed map[string]bool, already bool, err error) {
	if d.config == nil {
		return "", "", nil, false, errors.New("om_lessons: the daemon names no town, so the proposals have no directory to name")
	}
	townRoot = strings.TrimSpace(d.config.TownRoot)
	if townRoot == "" {
		return "", "", nil, false, errors.New("om_lessons: the daemon names no town root, so the filed classes have no record to live in")
	}
	week = omLessonsISOWeek(at)
	filed, err = loadOmLessonsFiled(townRoot, week)
	if err != nil {
		return townRoot, week, nil, false, fmt.Errorf("om_lessons: reading the classes filed in %s: %w", week, err)
	}
	return townRoot, week, filed, filed[omLessonsDigestKey], nil
}
