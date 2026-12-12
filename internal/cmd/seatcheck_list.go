package cmd

import (
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// listClosedBeadsSince returns the beads of store closed and updated since, with their notes and closed times.
func listClosedBeadsSince(store beads.Client, since time.Time) ([]seatCheckBead, error) {
	issues, err := store.List(beads.ListOptions{Status: "closed", UpdatedAfter: since, Priority: beads.PriorityAny})
	if err != nil {
		return nil, fmt.Errorf("listing closed beads updated since %s: %w", since.Format(time.RFC3339), err)
	}
	out := make([]seatCheckBead, 0, len(issues))
	for _, is := range issues {
		out = append(out, seatCheckBead{ID: is.ID, Notes: is.Notes, Closed: beads.ParseIssueTime(is.ClosedAt)})
	}
	return out, nil
}
