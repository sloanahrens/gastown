package taskmap

// The placement for gt sweep timings (gt-mqwf02).
func init() {
	Register(
		Entry{Path: "sweep timings", Group: "review", Use: "Use this to read the recorded memory peaks and timing lines of one cluster sweep run without a cluster read.", Check: "gt sweep timings <rig> prints the run's timing lines and names the run on stderr"},
	)
}
