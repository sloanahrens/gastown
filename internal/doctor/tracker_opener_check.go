package doctor

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
)

// TrackerOpenerCheck opens each rig the route table puts on the tracker, and
// names the rigs whose store does not open.
type TrackerOpenerCheck struct {
	BaseCheck
	open beads.TrackerOpener // nil is beads.OpenTrackerStore
}

// NewTrackerOpenerCheck creates the tracker-opener check.
func NewTrackerOpenerCheck() *TrackerOpenerCheck {
	return &TrackerOpenerCheck{BaseCheck: BaseCheck{
		CheckName:        "tracker-opener",
		CheckDescription: "Open the store of each rig on a tracker route",
		CheckCategory:    CategoryInfrastructure,
	}}
}

// Run opens each tracker-route rig's store; unreadable routes or a failed open is an error.
func (c *TrackerOpenerCheck) Run(ctx *CheckContext) *CheckResult {
	res := &CheckResult{Name: c.Name(), Category: c.Category()}
	rigs, err := trackerRoutedRigs(ctx.TownRoot)
	if err != nil {
		res.Status = StatusError
		res.Message = "cannot read the town routes, so the tracker-route rigs are not known: " + err.Error()
		return res
	}
	if len(rigs) == 0 {
		res.Status = StatusSkipped
		res.Message = "no tracker-route rigs"
		return res
	}
	open := c.open
	if open == nil {
		open = beads.OpenTrackerStore
	}
	var failed []string
	for _, rig := range rigs {
		store, err := open(ctx.TownRoot, beads.ResolveBeadsDir(filepath.Join(ctx.TownRoot, rig)))
		if err == nil && store == nil {
			err = errors.New("tracker opener returned no store")
		}
		if err != nil {
			failed = append(failed, rig+": "+err.Error())
		}
	}
	if len(failed) > 0 {
		res.Status = StatusError
		res.Message = "tracker store did not open for " + strings.Join(failed, "; ")
		return res
	}
	res.Status = StatusOK
	res.Message = "tracker-route rigs: " + strings.Join(rigs, ", ")
	res.Details = rigs
	return res
}
