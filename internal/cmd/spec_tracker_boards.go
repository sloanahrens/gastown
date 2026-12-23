package cmd

import (
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/trackerclient"
)

// SpecTrackerBoards keeps one tick's tracker rig boards: each rig is read once.
type SpecTrackerBoards struct {
	townRoot string
	open     func(townRoot, beadsDir string) (beads.Client, error)
	boards   map[string]trackerBoard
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
	return &SpecTrackerBoards{townRoot: townRoot, open: open, boards: map[string]trackerBoard{}}
}

// Ready returns rigPath's ready beads. A store without DispatchBoard is a Dolt
// rig and returns fallback(rigPath). A tracker board also holds the rig's open
// split-label beads (specMergeSplitHeld); open and board errors are returned as
// is, and a failed split read returns the board with its specPartialBoardError.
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

// load reads rigPath's board once and keeps it; tracker is false for a Dolt rig.
func (s *SpecTrackerBoards) load(rigPath string) (trackerBoard, bool, error) {
	if kept, ok := s.boards[rigPath]; ok {
		return kept, true, nil
	}
	store, err := s.open(s.townRoot, beads.ResolveBeadsDir(rigPath))
	if err != nil {
		return trackerBoard{}, false, err
	}
	tracker, ok := store.(interface {
		DispatchBoard(beads.ReadyOptions) (trackerclient.Board, error)
	})
	if !ok {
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
