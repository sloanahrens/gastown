package taskmap

// Placement for gt town cluster record-live, which records the live control
// cluster's flags as the file gt town cluster drift compares against.
func init() {
	Register(
		Entry{Path: "town cluster record-live", Group: "host", Use: "Use this when the live cluster has changed and the drift compare must be brought up to date, to read the live objects and write their render flags to the record drift reads.", Check: "prints the record path and the drift command to run next"},
	)
}
