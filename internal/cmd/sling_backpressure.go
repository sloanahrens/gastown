package cmd

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/style"
)

// Landing-queue backpressure (gt-xidg, plan Task 3 / A3).
//
// Dispatch used to be unlimited: `gt sling` spawned a polecat whenever it was
// asked, whatever the rig's landing queue looked like. The queue is what the
// town can actually absorb, and the landing worker is its one lane per rig —
// so a run of slings while the queue was already deep produced polecats whose
// work waited behind a backlog, spending capacity on work that could not land
// any sooner. The queue is the rig's open gt:ready-to-land beads; it was the
// refinery's merge queue until gt-v4ssj.6.
//
// The knob is `merge_queue.max_ready_for_dispatch` in the target rig's
// settings file (`<rig>/settings/config.json`, where batch_max and the gate
// commands already live); zero, the default, leaves the guard off entirely.
// Above the ceiling a sling is refused with the count, and two things pass
// anyway: a bead labeled `rework` (the town has already paid for that work
// once, and it is what the queue is waiting on) and an explicit --force.

// errQueueBackpressure identifies a refusal, so callers and tests can match it
// with errors.Is without depending on the rig name in the message.
var errQueueBackpressure = errors.New("landing queue backpressure")

// queueBackpressureError is the typed refusal. It carries the numbers so a
// caller can report them without parsing the message, and the message is the
// operator-facing contract: it names the rig, the count, the ceiling, and the
// two ways through.
type queueBackpressureError struct {
	Rig   string
	Ready int
	Max   int
}

func (e *queueBackpressureError) Error() string {
	return fmt.Sprintf(dispatch.SlingRefusalMarker+" %s has %d beads waiting to land (> %d); pass --force or label the bead rework",
		e.Rig, e.Ready, e.Max)
}

func (e *queueBackpressureError) Unwrap() error { return errQueueBackpressure }

// dispatchMRLister is the slice of beads the guard reads. An interface so
// tests can count beads waiting to land without a Dolt server.
type dispatchMRLister interface {
	List(opts beads.ListOptions) ([]*beads.Issue, error)
}

// newDispatchMRLister builds the rig's landing-queue reader from the sling's
// stores, so the read is counted on its trace. A var so the daemon dispatch
// tests can substitute a fake lister.
var newDispatchMRLister = func(stores slingStores, rigPath string) dispatchMRLister {
	return stores.open(rigPath)
}

// checkSlingBackpressure refuses a dispatch while the target rig's landing queue
// is over its configured ceiling. It returns nil whenever the guard
// does not apply: no knob configured, --force, a rework bead, or an unreadable
// settings file or queue.
//
// The rig directory is derived the way the rig manager derives it (town root
// + rig name) rather than resolved through the manager, because this check
// deliberately runs before the spawn path does any of its work — including
// before the pool decision, which spends a tmux round trip and may claim a
// seat.
func checkSlingBackpressure(stores slingStores, townRoot, rigName string, opts SlingSpawnOptions) error {
	return slingBackpressure{
		lookupBead: func(townRoot, beadID string) (poolBead, error) { return poolBeadLookup(stores, townRoot, beadID) },
		lister:     func(rigPath string) dispatchMRLister { return newDispatchMRLister(stores, rigPath) },
	}.check(townRoot, rigName, opts)
}

// slingBackpressure is the backpressure guard's reads beyond the rig's
// settings files: the hooked bead's labels and the rig's landing queue.
type slingBackpressure struct {
	lookupBead func(townRoot, beadID string) (poolBead, error)
	lister     func(rigPath string) dispatchMRLister
}

// check is checkSlingBackpressure.
func (g slingBackpressure) check(townRoot, rigName string, opts SlingSpawnOptions) error {
	// The operator is overriding deliberately. Checked before ceiling so a
	// forced sling pays no settings or queue read.
	if opts.Force {
		return nil
	}

	// Rework is not new pressure on the queue: it is the bead whose work is
	// already in it (or was rejected out of it), and requeueing it is the way
	// the queue drains. Checked before ceiling so a rework bead pays no queue
	// read. An unreadable bead is treated as unlabeled — the sling's own bead
	// validation reports that failure, and the refusal below tells the
	// operator the two ways through.
	if opts.HookBead != "" {
		if bead, err := g.lookupBead(townRoot, opts.HookBead); err == nil && bead.hasLabel(reworkLabel) {
			return nil
		}
	}

	ready, maxReady, err := g.ceiling(townRoot, rigName)
	if err != nil {
		// Fail open. A settings file or queue we cannot read is not evidence
		// of a queue that is full, and refusing on a Dolt hiccup would stop
		// the whole town. Say so: silently dispatching through a ceiling the
		// operator believes is set is the failure this line exists to prevent.
		style.PrintWarning("could not read %s dispatch backpressure: %v", rigName, err)
		return nil
	}
	// Guard off.
	if maxReady <= 0 {
		return nil
	}
	if ready > maxReady {
		return &queueBackpressureError{Rig: rigName, Ready: ready, Max: maxReady}
	}
	return nil
}

// ceiling reads the rig's landing-queue limit and, while the limit is set, the
// queue's current depth. A limit of zero or less means the guard is off and no
// queue read happens. An unreadable rig settings file and a failing queue read
// are returned to the caller, which decides how to treat them: check warns and
// passes.
//
// It is the one read of "how full is the rig's landing queue, and what is its
// ceiling", so a later dispatcher can ask the same question without a second
// count (gt-p0fst1).
func (g slingBackpressure) ceiling(townRoot, rigName string) (ready, limit int, err error) {
	rigPath := filepath.Join(townRoot, rigName)

	// A missing rig-local settings/config.json is not an error: the ceiling
	// may still be set at the rig-root or repo tier, so the resolver runs
	// either way. Only a genuinely unreadable rig-local file (parse error,
	// permissions) is returned; check fails open on it, as it always has.
	if _, err := config.LoadRigSettings(filepath.Join(rigPath, "settings", "config.json")); err != nil && !errors.Is(err, config.ErrNotFound) {
		return 0, 0, fmt.Errorf("reading %s settings: %w", rigName, err)
	}

	limit = rig.ResolveMergeQueueConfig(townRoot, rigName).GetMaxReadyForDispatch()
	if limit <= 0 {
		return 0, limit, nil
	}

	ready, err = countReadyToLand(g.lister(rigPath), rigName)
	if err != nil {
		return 0, limit, fmt.Errorf("reading %s landing queue: %w", rigName, err)
	}
	return ready, limit, nil
}

// landingHold answers that question for the spec dispatcher as a skip-line
// sentence: empty when the guard is off or the queue is not over its limit,
// otherwise "gastown has 23 beads waiting to land (> 8)" (gt-2jr9t0). Unlike
// check, a read error is returned rather than failed open: "" with a nil
// error would read as room to dispatch.
func (g slingBackpressure) landingHold(townRoot, rigName string) (string, error) {
	ready, limit, err := g.ceiling(townRoot, rigName)
	if err != nil {
		return "", err
	}
	if ready <= limit {
		return "", nil
	}
	return fmt.Sprintf("%s has %d beads waiting to land (> %d)", rigName, ready, limit), nil
}

// countReadyToLand counts the rig's work beads waiting for the landing
// worker: open beads labeled gt:ready-to-land. It replaced the ready-MR count
// when the merge queue was deleted (gt-v4ssj.6); the landing worker drains
// this queue the way the refinery drained MRs.
//
// IsActionable, not IsTerminal: the count must match what the worker will
// drain, or a parked bead fills the ceiling with work no landing will ever
// clear (gt-y7n1u).
func countReadyToLand(lister dispatchMRLister, _ string) (int, error) {
	issues, err := lister.List(beads.ListOptions{
		Label:    land.LabelReadyToLand,
		Priority: -1, // no priority filter
	})
	if err != nil {
		return 0, err
	}
	ready := 0
	for _, issue := range issues {
		if beads.IssueStatus(issue.Status).IsActionable() {
			ready++
		}
	}
	return ready, nil
}
