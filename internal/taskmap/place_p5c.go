package taskmap

// Placements for batch P5, part 3 (gt-ydx5es): gt polecat list through
// gt polecat nuke. List shows the polecats in a rig, and nuke destroys one
// finished polecat. Both sit in seats beside the session commands from parts
// 1 and 2.
//
// Group judgement: gt polecat nuke destroys the session, worktree, branch and
// agent bead of a polecat. It is seats, not roll, because it cleans up after
// one finished polecat rather than undoing a landing, and it is seats, not
// host, because the branch and worktree belong to the polecat's seat.
func init() {
	Register(
		Entry{Path: "polecat list", Group: "seats", Use: "Use this to see which polecats in a rig are working, done or stuck right now.", Check: "each polecat is listed as <rig>/<name> with its state"},
		Entry{Path: "polecat nuke", Group: "seats", Use: "Use this when a polecat's work is merged and its session, worktree, branch and agent bead should all be destroyed, after a --dry-run shows nothing blocks it.", Check: "the run ends with Nuked <n> polecat(s)"},
	)
}
