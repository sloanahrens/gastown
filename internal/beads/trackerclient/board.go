package trackerclient

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/tracker/api"
)

// Board is a rig's dispatch board: its ready issues, and each one's children.
type Board struct {
	Ready    []*beads.Issue
	Children map[string][]*beads.Issue
}

// DispatchBoard reads the rig's dispatch board in one request: its ready issues
// and their children. Unassigned and Limit are not sent: the board is unassigned
// and unlimited by definition.
func (c *Client) DispatchBoard(opts beads.ReadyOptions) (Board, error) {
	resp, err := c.tc.DispatchBoard(ctx(), api.DispatchBoardRequest{Rigs: []string{c.rig}, ExcludeLabels: opts.ExcludeLabels, ExcludeTypes: opts.ExcludeTypes})
	if err != nil {
		return Board{}, mapErr(err)
	}
	return BoardFrom(c.rig, resp)
}

// BoardFrom turns the board answer into rig's Board; a rig in Errors or in neither map is an error.
func BoardFrom(rig string, resp api.DispatchBoardResponse) (Board, error) {
	if msg, ok := resp.Errors[rig]; ok {
		return Board{}, fmt.Errorf("trackerclient: dispatch board for rig %s: %s", rig, msg)
	}
	read, ok := resp.Rigs[rig]
	if !ok {
		return Board{}, fmt.Errorf("trackerclient: dispatch board has no answer for rig %s", rig)
	}
	b := Board{Ready: issues(read.Ready), Children: map[string][]*beads.Issue{}}
	for _, r := range read.Ready {
		kids := []*beads.Issue{}
		for _, c := range read.Children[r.ID] {
			kids = append(kids, &beads.Issue{ID: c.ID, Status: c.Status})
		}
		b.Children[r.ID] = kids
	}
	return b, nil
}
