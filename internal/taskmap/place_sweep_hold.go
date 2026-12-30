package taskmap

// The placements for gt sweep hold and gt sweep release (gt-l06k0e).
func init() {
	Register(
		Entry{Path: "sweep hold", Group: "host", Use: "Use this to record a sweep hold on the town this command runs in, with the owner from BEADS_ACTOR. While the hold is set the daemon starts no sweep cycle; a running one finishes.", Check: "gt sweep hold --reason <why> --for <duration> prints the owner, reason and end time, refuses an empty owner or reason, a missing or invalid duration and a duration over 4h, and refuses a second hold while one is set"},
		Entry{Path: "sweep release", Group: "host", Use: "Use this when a sweep hold is no longer needed, to lift it from the town this command runs in.", Check: "gt sweep release prints sweep hold released when a hold was removed, or no sweep hold was set when none was there"},
	)
}
