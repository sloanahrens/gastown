package beads

import "fmt"

// TrackerStore is the store a tracker-backed rig's calls go to: the Client and
// Admin surfaces, served by the tracker client rather than bd.
//
// Close, CloseWithReason and ForceCloseWithReason return a *PartialCloseError
// when a batch closes some of its ids, naming the closed and not-closed ids. The
// caller gets that error unchanged, so errors.As sees the same ids the store
// reported. Release, ReleaseIfAssignee and TransferIfAssignee return the store's
// error as it is. No close or release is retried through bd.
type TrackerStore interface {
	Client
	Admin
	// Blocked returns the issues under an open blocker, as bd blocked lists them.
	Blocked() ([]*Issue, error)
}

// TrackerOpener opens the tracker store for beadsDir, a rig's beads directory
// on the tracker route. townRoot is the town that holds the route table.
type TrackerOpener func(townRoot, beadsDir string) (TrackerStore, error)

// trackerOpenerDefault is the process default, set once at start by
// RegisterTrackerOpener.
var trackerOpenerDefault TrackerOpener

// RegisterTrackerOpener sets the process default TrackerOpener. Call it once,
// before any wrapper makes a call.
func RegisterTrackerOpener(open TrackerOpener) {
	trackerOpenerDefault = open
}

// WithTrackerOpener sets the opener this wrapper, and the wrappers derived from
// it, use instead of the process default. Tests use it.
func WithTrackerOpener(open TrackerOpener) Option {
	return func(f *beadsFields) { f.trackerOpen = open }
}

// trackerStore returns the store that serves this wrapper's calls, or nil when
// bd serves them. With no opener it reads no route. An error from the route
// read or the opener is returned, and the caller must not fall back to bd.
func (b *Beads) trackerStore() (TrackerStore, error) {
	open := b.trackerOpen
	if open == nil {
		open = trackerOpenerDefault
	}
	if open == nil {
		return nil, nil
	}
	onTracker, err := b.onTrackerRoute()
	if err != nil || !onTracker {
		return nil, err
	}
	beadsDir := b.getResolvedBeadsDir()
	store, err := open(b.getTownRoot(), beadsDir)
	if err != nil {
		return nil, fmt.Errorf("opening the tracker store for %s: %w", beadsDir, err)
	}
	if store == nil {
		return nil, fmt.Errorf("tracker opener returned no store for %s", beadsDir)
	}
	return store, nil
}
