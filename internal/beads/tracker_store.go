package beads

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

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

// OpenTrackerStore opens beadsDir through the process default opener. It returns
// the opener's store and error unchanged, or an error when none is registered.
func OpenTrackerStore(townRoot, beadsDir string) (TrackerStore, error) {
	if trackerOpenerDefault == nil {
		return nil, errors.New("no tracker opener is registered")
	}
	return trackerOpenerDefault(townRoot, beadsDir)
}

// WithTrackerOpener sets the opener this wrapper, and the wrappers derived from
// it, use instead of the process default. Tests use it.
func WithTrackerOpener(open TrackerOpener) Option {
	return func(f *beadsFields) { f.trackerOpen = open }
}

// trackerStore returns the store that serves this wrapper's calls, or nil when
// bd serves them. ids are the bead ids the call names (see routeWrapper). An
// error from the route read, the id decision or the opener is returned, and the
// caller must not fall back to bd.
func (b *Beads) trackerStore(ids ...string) (TrackerStore, error) {
	return b.openRouteStore(b.routeWrapper, ids)
}

// idTrackerStore is trackerStore for the dependency and release calls that name
// bead ids. An ordinary wrapper, neither pinned nor plain, decides by the rig each
// id names (see idRouteWrapper), as a plain wrapper does, instead of by its own
// directory. A pinned or rig-local wrapper keeps its directory, and a plain one
// keeps trackerStore's rule.
func (b *Beads) idTrackerStore(ids ...string) (TrackerStore, error) {
	if b.noRoute || b.plain || len(ids) == 0 {
		return b.trackerStore(ids...)
	}
	return b.openRouteStore(b.idRouteWrapper, ids)
}

// openRouteStore opens the store for the wrapper route picks for ids, or returns
// nil when bd serves the call. An error from route, the route read or the opener
// is returned, and the caller must not fall back to bd.
func (b *Beads) openRouteStore(route func([]string) (*Beads, error), ids []string) (TrackerStore, error) {
	open := b.trackerOpen
	if open == nil {
		open = trackerOpenerDefault
	}
	if open == nil {
		return nil, nil
	}
	r, err := route(ids)
	if err != nil {
		return nil, err
	}
	onTracker, err := r.onTrackerRoute()
	if err != nil || !onTracker {
		return nil, err
	}
	beadsDir := r.getResolvedBeadsDir()
	store, err := open(r.getTownRoot(), beadsDir)
	if err != nil {
		return nil, fmt.Errorf("opening the tracker store for %s: %w", beadsDir, err)
	}
	if store == nil {
		return nil, fmt.Errorf("tracker opener returned no store for %s", beadsDir)
	}
	return store, nil
}

// routeWrapper is the wrapper whose beads directory decides the store for b's
// calls. A plain wrapper decides by the BEADS_DIR its env names, else by the ids
// a call names (see idRouteWrapper), else by its own directory. Every other
// wrapper decides by its own directory.
func (b *Beads) routeWrapper(ids []string) (*Beads, error) {
	if !b.plain {
		return b, nil
	}
	if dir, ok := envBeadsDir(b.workDir, b.plainEnv); ok {
		return newBeads(beadsFields{workDir: b.workDir, beadsDir: dir}), nil
	}
	if len(ids) == 0 {
		return b, nil
	}
	return b.idRouteWrapper(ids)
}

// idRouteWrapper decides a plain call that names ids the way bd routes them: each
// id's rig is ResolveBeadsDirForID from the wrapper's beads directory. A tracker
// rig among the ids must be the only rig they name, else the call is refused,
// not sent to bd.
func (b *Beads) idRouteWrapper(ids []string) (*Beads, error) {
	home := b.getResolvedBeadsDir()
	var dirs []string
	for _, id := range ids {
		if dir := ResolveBeadsDirForID(home, id); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	for _, dir := range dirs {
		onTracker, err := newBeads(beadsFields{workDir: b.workDir, beadsDir: dir}).onTrackerRoute()
		switch {
		case err != nil:
			return nil, err
		case onTracker && len(dirs) > 1:
			return nil, fmt.Errorf("beads: ids %s span a tracker rig and another rig", strings.Join(ids, ", "))
		}
	}
	return newBeads(beadsFields{workDir: b.workDir, beadsDir: dirs[0]}), nil
}

// envBeadsDir is the BEADS_DIR that env sets, the first entry as the bd gateway
// reads it. A relative value is relative to workDir, where bd starts. It reports
// false when env sets none, or sets it empty.
func envBeadsDir(workDir string, env []string) (string, bool) {
	for _, kv := range env {
		k, v, found := strings.Cut(kv, "=")
		if !found || k != "BEADS_DIR" {
			continue
		}
		if v == "" {
			return "", false
		}
		if !filepath.IsAbs(v) {
			v = filepath.Join(workDir, v)
		}
		return v, true
	}
	return "", false
}
