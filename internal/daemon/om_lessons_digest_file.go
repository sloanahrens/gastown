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

// fileOmLessonsDigest files the week's digest bead once. A week whose record
// already holds the digest key logs the skip and files nothing. A create the
// writer refuses returns its error and records nothing, so the next call tries
// again. A save that fails after the bead is made returns an error naming that
// bead; the week is then unrecorded, so a later call in the week files again.
func (d *Daemon) fileOmLessonsDigest(at time.Time, window string, proposals []omlessons.Proposal) error {
	townRoot, week, filed, already, err := d.omLessonsDigestWeek(at)
	if err != nil {
		return err
	}
	if already {
		d.logger.Printf("om_lessons: the digest for %s was already filed, skipping", week)
		return nil
	}
	id, err := d.createOmLessonsDigestBead(window, proposals)
	if err != nil {
		return err
	}
	filed[omLessonsDigestKey] = true
	if err := saveOmLessonsFiled(townRoot, week, filed); err != nil {
		return fmt.Errorf("om_lessons: recording the digest bead %s in %s: %w", id, week, err)
	}
	return nil
}
