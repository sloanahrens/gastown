package cmd

import "github.com/steveyegge/gastown/internal/beads"

// specTickReaders returns the tick's ready and children reads, both served by
// the one SpecTrackerBoards holder, so a tracker rig's board is requested once
// per tick. A Dolt rig falls back to readyFallback or childrenFallback; a
// tracker error is returned as is, never from the fallback.
func specTickReaders(boards *SpecTrackerBoards, readyFallback func(rigPath string) ([]*beads.Issue, error), childrenFallback func(dir string, ids []string) (map[string][]*beads.Issue, error)) (func(rigPath string) ([]*beads.Issue, error), func(dir string, ids []string) (map[string][]*beads.Issue, error)) {
	ready := func(rigPath string) ([]*beads.Issue, error) {
		return boards.Ready(rigPath, readyFallback)
	}
	children := func(dir string, ids []string) (map[string][]*beads.Issue, error) {
		return boards.Children(dir, ids, childrenFallback)
	}
	return ready, children
}
