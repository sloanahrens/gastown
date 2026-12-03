package cmd

import (
	"fmt"
	"strings"
)

// overseerBacklog counts the ready beads waiting for a polecat seat. The board
// is the ready board itself, not a dry-run tick report: a held tick returns
// before it reads candidates, so a report would read zero while the hold stalls
// the town. A board with read errors is an error and never a count, so an
// unread board cannot pass for an empty one.
func overseerBacklog(board func() specBoardRead) (int, error) {
	read := board()
	if len(read.Errors) > 0 {
		return 0, fmt.Errorf("reading the ready board: %s", strings.Join(read.Errors, "; "))
	}
	return len(read.Candidates), nil
}
