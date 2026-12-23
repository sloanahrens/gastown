package cmd

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/trackerclient"
)

// SpecTrackerBoards keeps one tick's tracker rig boards: each rig is read once.
type SpecTrackerBoards struct {
	townRoot string
	open     func(townRoot, beadsDir string) (beads.Client, error)
	// onTracker reports whether a rig is routed to the tracker; nil means beads.RigOnTracker.
	onTracker func(townRoot, rigName string) (bool, error)
	boards    map[string]trackerBoard
	// dolt holds the rigs known to read through their fallbacks, so they are not opened again.
	dolt map[string]bool
}

// trackerBoard is the kept DispatchBoard answer, or its error, for one rig.
type trackerBoard struct {
	ready    []*beads.Issue
	children map[string][]*beads.Issue
	// boardErr is the board request's error only: the children do not depend on the split read.
	boardErr error
	// err is the ready answer's error: the board error, or a failed split read.
	err error
}

// NewSpecTrackerBoards returns an empty holder for one tick.
func NewSpecTrackerBoards(townRoot string, open func(townRoot, beadsDir string) (beads.Client, error)) *SpecTrackerBoards {
	return &SpecTrackerBoards{townRoot: townRoot, open: open, onTracker: beads.RigOnTracker, boards: map[string]trackerBoard{}, dolt: map[string]bool{}}
}

// Ready returns rigPath's ready beads. A rig that reads through its fallbacks
// (see load) returns fallback(rigPath). A tracker board also holds the rig's open
// split-label beads (specMergeSplitHeld); a board error is returned as is, and a
// failed split read returns the board with its specPartialBoardError. An open
// error on a tracker-routed rig, or an unreadable route table, is returned with
// no fallback.
func (s *SpecTrackerBoards) Ready(rigPath string, fallback func(rigPath string) ([]*beads.Issue, error)) ([]*beads.Issue, error) {
	kept, tracker, err := s.load(rigPath)
	if err != nil {
		return nil, err
	}
	if !tracker {
		return fallback(rigPath)
	}
	return kept.ready, kept.err
}

// Children returns the children of the ids the rig's board keys, from the board
// Ready reads; an unkeyed id is left out. A Dolt rig returns fallback(dir, ids),
// and a board error is returned, never fallen back from.
func (s *SpecTrackerBoards) Children(dir string, ids []string, fallback func(dir string, ids []string) (map[string][]*beads.Issue, error)) (map[string][]*beads.Issue, error) {
	kept, tracker, err := s.load(dir)
	if err != nil {
		return nil, err
	}
	if !tracker {
		return fallback(dir, ids)
	}
	if kept.boardErr != nil {
		return nil, kept.boardErr
	}
	out := map[string][]*beads.Issue{}
	for _, id := range ids {
		if kids, ok := kept.children[id]; ok {
			out[id] = kids
		}
	}
	return out, nil
}

// load reads rigPath's board once and keeps it. tracker is false for a rig that
// reads through its fallbacks: a Dolt rig, or a rig whose store fails to open
// while it is not routed to the tracker; that rig is remembered in dolt. An open
// error on a tracker-routed rig is returned, never read as a Dolt rig, and so is
// an error reading the route table.
func (s *SpecTrackerBoards) load(rigPath string) (trackerBoard, bool, error) {
	if kept, ok := s.boards[rigPath]; ok {
		return kept, true, nil
	}
	if s.dolt[rigPath] {
		return trackerBoard{}, false, nil
	}
	store, err := s.open(s.townRoot, beads.ResolveBeadsDir(rigPath))
	if err != nil {
		routed, routeErr := s.routedToTracker(rigPath)
		if routeErr != nil {
			return trackerBoard{}, false, errors.Join(err, routeErr)
		}
		if routed {
			return trackerBoard{}, false, err
		}
		s.dolt[rigPath] = true
		return trackerBoard{}, false, nil
	}
	tracker, ok := store.(interface {
		DispatchBoard(beads.ReadyOptions) (trackerclient.Board, error)
	})
	if !ok {
		s.dolt[rigPath] = true
		return trackerBoard{}, false, nil
	}
	board, err := tracker.DispatchBoard(specReadyOptions())
	kept := trackerBoard{children: board.Children, boardErr: err, err: err}
	if err == nil {
		kept.ready, kept.err = specMergeSplitHeld(store, board.Ready)
	}
	s.boards[rigPath] = kept
	return kept, true, nil
}

// routedToTracker asks the route table whether rigPath's rig is on the tracker.
// The rig's name is the first element of rigPath below the town root.
func (s *SpecTrackerBoards) routedToTracker(rigPath string) (bool, error) {
	route := s.onTracker
	if route == nil {
		route = beads.RigOnTracker
	}
	rel, err := filepath.Rel(s.townRoot, rigPath)
	if err != nil {
		return false, err
	}
	rigName, _, _ := strings.Cut(rel, string(filepath.Separator))
	return route(s.townRoot, rigName)
}
