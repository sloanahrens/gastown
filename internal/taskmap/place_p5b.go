package taskmap

// Placements for batch P5, part 2 (gt-fbm5x5): gt polecat git-state through
// gt polecat identity reconcile. Git-state sits in seats beside part 1's
// polecat commands, and the identity group holds only the reconcile.
//
// Group judgement: gt polecat identity reconcile takes dolt, not seats. It
// deletes one finished legacy agent bead row from the town database, so the
// thing it repairs is the beads store, not a seat.
func init() {
	Register(
		Entry{Path: "polecat git-state", Group: "seats", Use: "Use this when you are about to end or remove a polecat's seat, to see whether its worktree still holds work that would be lost.", Check: "the Verdict line reads CLEAN (safe to kill)"},
		Entry{Path: "polecat identity", Group: "seats", Use: "Use this to find the command that deletes retired agent-bead records left by the old identity commands."},
		Entry{Path: "polecat identity reconcile", Group: "dolt", Use: "Use this when a finished legacy agent-bead row is still in the town database and must be deleted.", Check: "the run prints deleted <id>: legacy town row removed"},
	)
}
