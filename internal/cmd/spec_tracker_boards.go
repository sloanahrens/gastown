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
	ready []*beads.Issue
	err   error
}

// NewSpecTrackerBoards returns an empty holder for one tick.
func NewSpecTrackerBoards(townRoot string, open func(townRoot, beadsDir string) (beads.Client, error)) *SpecTrackerBoards {
	return &SpecTrackerBoards{townRoot: townRoot, open: open, boards: map[string]trackerBoard{}}
}

// Ready returns rigPath's ready beads. A store without DispatchBoard is a Dolt
// rig and returns fallback(rigPath); open and board errors are returned as is.
func (s *SpecTrackerBoards) Ready(rigPath string, fallback func(rigPath string) ([]*beads.Issue, error)) ([]*beads.Issue, error) {
	if kept, ok := s.boards[rigPath]; ok {
		return kept.ready, kept.err
	}
	store, err := s.open(s.townRoot, beads.ResolveBeadsDir(rigPath))
	if err != nil {
		return nil, err
	}
	tracker, ok := store.(interface {
		DispatchBoard(beads.ReadyOptions) (trackerclient.Board, error)
	})
	if !ok {
		return fallback(rigPath)
	}
	board, err := tracker.DispatchBoard(specReadyOptions())
	if err != nil {
		board.Ready = nil
	}
	s.boards[rigPath] = trackerBoard{ready: board.Ready, err: err}
	return board.Ready, err
}
