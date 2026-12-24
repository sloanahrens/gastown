package scorecard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/land"
)

// errNoRigBeads is a rig whose beads directory does not exist. It wraps
// beads.ErrNotFound, so Show reads it as no bead to find, and Label tells it
// from a bead missing in a rig that has a directory.
var errNoRigBeads = fmt.Errorf("no beads directory: %w", beads.ErrNotFound)

// Refs in Item.Refs the adapters keep.
const (
	refRig  = "rig"
	refHead = "head"
)

// landingNotes reads one bead's notes from its rig's beads store.
type landingNotes interface {
	Notes(rig, bead string) (string, error)
}

// townNotes reads each rig through a bd-backed store, one per rig per adapter.
type townNotes struct {
	town   string
	stores map[string]*beads.Beads
	// warn tells the operator about the beads a batch read found gone; nil
	// means stderr through warnf. A test sets it to see the warning without
	// swapping os.Stderr.
	warn func(format string, args ...any)
}

func (t *townNotes) Notes(rig, bead string) (string, error) {
	issue, err := t.Show(rig, bead)
	if err != nil {
		return "", err
	}
	return issue.Notes, nil
}

// Show reads one bead from its rig's beads store. A rig whose beads directory
// does not exist has no bead to find, so it reads as not found.
func (t *townNotes) Show(rig, bead string) (*beads.Issue, error) {
	b, err := t.store(rig)
	if err != nil {
		return nil, err
	}
	return b.Show(bead)
}

// ShowAll reads several of a rig's beads in as few calls as it can. A rig whose
// store cannot be opened, a bead it does not hold and a failed call all leave
// the bead out of the result, for the caller to read one at a time. The beads
// gone from the store are said once, on the rig's own line, so a caller looping
// over rigs names the rig each count is of; the error carries the rest of what
// failed, and the result still holds what was read.
func (t *townNotes) ShowAll(rig string, ids []string) (map[string]*beads.Issue, error) {
	b, err := t.store(rig)
	if err != nil {
		return nil, fmt.Errorf("opening %s's beads: %w", rig, err)
	}
	warn := t.warn
	if warn == nil {
		warn = warnf
	}
	got, err := showAll(b, ids)
	return got, warnShowErr(warn, rig, err)
}

// rigShowAller reads several of a rig's beads at once. townNotes is one.
type rigShowAller interface {
	ShowAll(rig string, ids []string) (map[string]*beads.Issue, error)
}

// List reads the rig's beads matching opts. A rig with no beads directory fails
// the listing rather than listing none: a rule that reads an empty list would
// label as if it had looked.
func (t *townNotes) List(rig string, opts beads.ListOptions) ([]*beads.Issue, error) {
	b, err := t.store(rig)
	if err != nil {
		return nil, err
	}
	return b.List(opts)
}

// store returns the rig's beads store, opened on first use.
func (t *townNotes) store(rig string) (*beads.Beads, error) {
	if b, ok := t.stores[rig]; ok {
		return b, nil
	}
	dir := doltserver.FindRigBeadsDir(t.town, rig)
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("rig %s: %w", rig, errNoRigBeads)
	} else if err != nil {
		return nil, fmt.Errorf("reading the beads directory for rig %s: %w", rig, err)
	}
	b := beads.New(dir)
	t.stores[rig] = b
	return b, nil
}

// reviewsByBead reads the whole review log, grouped by bead in log order.
func reviewsByBead(reviews *land.ReviewsFile) (map[string][]land.ReviewRecord, error) {
	recs, err := reviews.Since(time.Time{})
	if err != nil {
		return nil, fmt.Errorf("reading the om reviews: %w", err)
	}
	rows := make(map[string][]land.ReviewRecord, len(recs))
	for _, rec := range recs {
		rows[rec.BeadID] = append(rows[rec.BeadID], rec)
	}
	return rows, nil
}

// firstAttemptRejected reports whether the bead's first attempt rejected the
// work, for a line logged at logged. rows are the bead's review records in log
// order. ok is false when the line is unlabeled: the bead has no first attempt,
// the line was logged at or after that verdict (so the line cannot have been
// judged on it), or the verdict is neither an approval nor a rejection.
func firstAttemptRejected(rows []land.ReviewRecord, logged time.Time) (rejected, ok bool) {
	for _, r := range rows {
		if r.Attempt != 1 {
			continue
		}
		if !logged.Before(r.At) {
			return false, false
		}
		if r.IsRejection() {
			return true, true
		}
		if r.Verdict == land.VerdictApprove {
			return false, true
		}
		return false, false
	}
	return false, false
}
