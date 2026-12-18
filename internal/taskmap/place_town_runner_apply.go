package taskmap

// Placement for gt town runner apply, which applies one runner plan the deployer has been asked for.
func init() {
	Register(
		Entry{Path: "town runner apply", Group: "host", Use: "Use this to apply a gate runner plan the deployer has been asked for, when landings must stop around the apply; it holds landings, waits for the gate and post-land runs, and releases the hold on every exit."},
	)
}
