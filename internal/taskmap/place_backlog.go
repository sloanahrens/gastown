package taskmap

// Placements for gt backlog, the read-only stale-bead report. The parent
// command exists only to reach digest, the map's one verb.
func init() {
	Register(
		Entry{Path: "backlog", Group: "orient", Use: "Use this to see which stale-bead report fits the job when you are not sure which one to run."},
		Entry{Path: "backlog digest", Group: "orient", Use: "Use this to find beads in every rig and in the town tracker and the claude tracker that nobody has touched for two weeks, so you know what to pick up, close or reshape."},
	)
}
