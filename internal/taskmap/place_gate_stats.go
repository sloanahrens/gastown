package taskmap

// The placement for `land gate-stats`, which counts failed gate runs by rig
// and failed check from the current gate-runs file.
func init() {
	Register(
		Entry{
			Path:  "land gate-stats",
			Group: "review",
			Use:   "Use this when the gate keeps rejecting landings and you need to see which check fails most, by rig, in the current gate-runs file.",
		},
	)
}
