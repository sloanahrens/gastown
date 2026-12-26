package taskmap

// Placement for gt town read (gt-m4suar), which prints the last lines of one
// listed town log or record file. It takes host, as the town-state commands do.
func init() {
	Register(
		Entry{Path: "town read", Group: "host", Use: "Use this when you need the last lines of one town log or record file, such as the daemon log, and have no cluster credential to read it.", Check: "`gt town read daemon-log` prints the daemon log's last 200 lines; an unknown name exits 1 with nothing on stdout"},
	)
}
