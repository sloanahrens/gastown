package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/trackerclient"
)

// errDoltFallback marks a rig that reads through its fallbacks: its store failed
// to open and it is not routed to the tracker. load wraps the open error in it.
var errDoltFallback = errors.New("reads through its fallbacks")

// SpecTrackerBoards keeps one tick's tracker rig boards: each rig is read once.
type SpecTrackerBoards struct {
	townRoot string
	open     func(townRoot, beadsDir string) (beads.Client, error)
	// onTracker reports whether a rig is routed to the tracker; NewSpecTrackerBoards sets it to beads.RigOnTracker.
	onTracker func(townRoot, rigName string) (bool, error)
	// logf writes a line in the tick's stderr style; NewSpecTrackerBoards sets it.
	logf   func(format string, args ...any)
	boards map[string]trackerBoard
	// dolt holds each rig known to read through its fallbacks, keyed to its open error (nil when its store opened without a DispatchBoard).
	dolt map[string]error
	// failed holds each tracker-routed rig whose store failed to open, keyed to that open error, so a later read neither reopens nor reads the route table.
	failed map[string]error
}

// trackerBoard is the kept DispatchBoard answer, or its error, for one rig.
type trackerBoard struct {
	// store is the rig's open store, which Children reads unkeyed ids through.
	store    beads.Client
	ready    []*beads.Issue
	children map[string][]*beads.Issue
	// boardErr is the board request's error only: the children do not depend on the split read.
	boardErr error
	// err is the ready answer's error: the board error, or a failed split read.
	err error
}

// NewSpecTrackerBoards returns an empty holder for one tick.
func NewSpecTrackerBoards(townRoot string, open func(townRoot, beadsDir string) (beads.Client, error)) *SpecTrackerBoards {
	logf := func(format string, args ...any) { fmt.Fprintf(os.Stderr, "spec dispatch: "+format+"\n", args...) }
	return &SpecTrackerBoards{townRoot: townRoot, open: open, onTracker: beads.RigOnTracker, logf: logf, boards: map[string]trackerBoard{}, dolt: map[string]error{}, failed: map[string]error{}}
}

// Ready returns rigPath's ready beads. A rig that reads through its fallbacks
// (see load), including one whose store failed to open and is not routed to the
// tracker, returns fallback(rigPath). A tracker board also holds the rig's open
// split-label beads (specMergeSplitHeld); a board error is returned as is, and a
// failed split read returns the board with its specPartialBoardError. An open
// error on a tracker-routed rig, or an unreadable route table, is returned with
// no fallback.
func (s *SpecTrackerBoards) Ready(rigPath string, fallback func(rigPath string) ([]*beads.Issue, error)) ([]*beads.Issue, error) {
	kept, tracker, err := s.load(rigPath)
	if err != nil && !errors.Is(err, errDoltFallback) {
		return nil, err
	}
	if !tracker {
		return fallback(rigPath)
	}
	return kept.ready, kept.err
}

// Children returns the children of the ids asked for on a tracker rig. An id the
// rig's board keys is answered from the board Ready reads. An id the board does
// not key (a split-held container, say) is read alone through the store's
// ChildrenOf, in one call, so its children are never left out: leaving it out
// would read as "no children" and hide them. A ChildrenOf error, or a store
// without ChildrenOf, is returned and never falls back. A rig that reads through
// its fallbacks returns fallback(dir, ids), and a board error is returned, never
// fallen back from.
func (s *SpecTrackerBoards) Children(dir string, ids []string, fallback func(dir string, ids []string) (map[string][]*beads.Issue, error)) (map[string][]*beads.Issue, error) {
	kept, tracker, err := s.load(dir)
	if err != nil && !errors.Is(err, errDoltFallback) {
		return nil, err
	}
	if !tracker {
		return fallback(dir, ids)
	}
	if kept.boardErr != nil {
		return nil, kept.boardErr
	}
	out := map[string][]*beads.Issue{}
	var unkeyed []string
	for _, id := range ids {
		if kids, ok := kept.children[id]; ok {
			out[id] = kids
		} else {
			unkeyed = append(unkeyed, id)
		}
	}
	if len(unkeyed) == 0 {
		return out, nil
	}
	reader, ok := kept.store.(interface {
		ChildrenOf(...string) (map[string][]*beads.Issue, error)
	})
	if !ok {
		return nil, fmt.Errorf("tracker store has no ChildrenOf to read unkeyed ids %v", unkeyed)
	}
	read, err := reader.ChildrenOf(unkeyed...)
	if err != nil {
		return nil, err
	}
	for _, id := range unkeyed {
		if kids, ok := read[id]; ok {
			out[id] = kids
		}
	}
	return out, nil
}

// load reads rigPath's board once and keeps it. tracker is false for a rig that
// reads through its fallbacks, and load then returns nil or an error wrapping
// errDoltFallback: a Dolt rig whose store has no DispatchBoard, or a rig whose
// store fails to open while it is not routed to the tracker. That rig is
// remembered in dolt, and its open error is logged once, when it is first
// remembered. An open error on a tracker-routed rig is returned, never read as a
// Dolt rig, and so is an error reading the route table. A tracker-routed open
// error is remembered in failed, so the rig is not opened or routed again.
func (s *SpecTrackerBoards) load(rigPath string) (trackerBoard, bool, error) {
	key := s.rigKey(rigPath)
	if kept, ok := s.boards[key]; ok {
		return kept, true, nil
	}
	if openErr, ok := s.dolt[key]; ok {
		return trackerBoard{}, false, doltFallback(openErr)
	}
	if openErr, ok := s.failed[key]; ok {
		return trackerBoard{}, false, openErr
	}
	store, err := s.open(s.townRoot, beads.ResolveBeadsDir(rigPath))
	if err != nil {
		routed, routeErr := s.routedToTracker(rigPath)
		if routeErr != nil {
			return trackerBoard{}, false, errors.Join(err, routeErr)
		}
		if routed {
			s.failed[key] = err
			return trackerBoard{}, false, err
		}
		s.dolt[key] = err
		s.logf("rig %s store did not open, reading through its fallbacks: %v", rigPath, err)
		return trackerBoard{}, false, doltFallback(err)
	}
	tracker, ok := store.(interface {
		DispatchBoard(beads.ReadyOptions) (trackerclient.Board, error)
	})
	if !ok {
		s.dolt[key] = nil
		return trackerBoard{}, false, nil
	}
	board, err := tracker.DispatchBoard(specReadyOptions())
	kept := trackerBoard{store: store, children: board.Children, boardErr: err, err: err}
	if err == nil {
		kept.ready, kept.err = specMergeSplitHeld(store, board.Ready)
	}
	s.boards[key] = kept
	return kept, true, nil
}

// doltFallback is the load error for a rig that reads through its fallbacks: nil
// when the rig has no open error, else errDoltFallback wrapping the open error.
func doltFallback(openErr error) error {
	if openErr == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", errDoltFallback, openErr)
}

// rigKey is the name the holder keeps rigPath's rig under: the first element of
// rigPath below the town root. The tick's ready read passes the rig's root and
// its children read the rig's beads directory (<rig>/mayor/rig), so keying by
// the path would request one rig's board twice in a tick. A path outside the
// town root is its own key.
func (s *SpecTrackerBoards) rigKey(rigPath string) string {
	root := filepath.Clean(s.townRoot) + string(filepath.Separator)
	rest, ok := strings.CutPrefix(filepath.Clean(rigPath), root)
	if !ok {
		return rigPath
	}
	rigName, _, _ := strings.Cut(rest, string(filepath.Separator))
	return rigName
}

// routedToTracker asks the route table whether rigPath's rig is on the tracker.
// The rig's name is the first element of rigPath below the town root.
func (s *SpecTrackerBoards) routedToTracker(rigPath string) (bool, error) {
	rel, err := filepath.Rel(s.townRoot, rigPath)
	if err != nil {
		return false, err
	}
	rigName, _, _ := strings.Cut(rel, string(filepath.Separator))
	return s.onTracker(s.townRoot, rigName)
}
