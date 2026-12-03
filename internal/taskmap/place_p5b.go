package taskmap

// Placements for batch P5, part 2 (gt-fbm5x5): gt polecat git-state.
// Git-state sits in seats beside part 1's polecat commands.
func init() {
	Register(
		Entry{Path: "polecat git-state", Group: "seats", Use: "Use this when you are about to end or remove a polecat's seat, to see whether its worktree still holds work that would be lost.", Check: "the Verdict line reads CLEAN (safe to kill)"},
	)
}
