package taskmap

// The placement of `gt usage weeks`, the save that keeps the Claude plan
// history after the Mac dashboard stops holding its series.
func init() {
	Register(
		Entry{Path: "usage weeks", Group: "cost", Use: "Use this to save the closed weeks of a Claude plan sample series read from stdin into the town's weekly history."},
	)
}
