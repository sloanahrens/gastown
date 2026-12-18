package doctor

import "strings"

// TrackerOpenerCheck names the rigs the route table puts on the tracker.
type TrackerOpenerCheck struct{ BaseCheck }

// NewTrackerOpenerCheck creates the tracker-opener check.
func NewTrackerOpenerCheck() *TrackerOpenerCheck {
	return &TrackerOpenerCheck{BaseCheck{
		CheckName:        "tracker-opener",
		CheckDescription: "Report which rigs are on a tracker route",
		CheckCategory:    CategoryInfrastructure,
	}}
}

// Run lists the tracker-route rigs; an unreadable route table is an error.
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
	res.Status = StatusOK
	res.Message = "tracker-route rigs: " + strings.Join(rigs, ", ")
	res.Details = rigs
	return res
}
