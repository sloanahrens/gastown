package taskmap

// Placement for gt town cluster preflight, the Secret check before a render applies.
func init() {
	Register(
		Entry{Path: "town cluster preflight", Group: "host", Use: "Use this when a render's mounted Secrets must be checked against a cluster before it is applied, to see which Secret the cluster does not hold.", Check: "prints present or missing for each mounted Secret, then the count checked"},
	)
}
