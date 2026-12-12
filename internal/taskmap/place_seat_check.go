package taskmap

// Placements for gt seat-check, the measure of seat checks across a provider
// switch. The parent command exists only to reach report, the map's one verb.
func init() {
	Register(
		Entry{Path: "seat-check", Group: "review", Use: "Use this to find the seat-check measure that compares seat checks across a provider switch."},
		Entry{Path: "seat-check report", Group: "review", Use: "Use this to compare seat-check results before and after a provider switch over a window of closed beads."},
	)
}
