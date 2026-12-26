package taskmap

// Placement for gt town list (gt-86l5qf), which prints the names, sizes and
// times of one listed town folder. It takes host, as the town-state commands do.
func init() {
	Register(
		Entry{Path: "town list", Group: "host", Use: "Use this to see the names, sizes and times of files in one listed town folder, such as a rig's gate logs, without reading their contents.", Check: "`gt town list gate-logs gastown` prints the folder's entries; with no name it lists the names"},
	)
}
