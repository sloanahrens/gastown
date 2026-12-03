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
		Entry{Path: "polecat identity reconcile", Group: "dolt", Use: "Use this when a finished legacy agent-bead row is still in the town database and must be deleted. With --rig-row --delete-only it instead deletes one finished gt:agent row from the rig database its id routes to, for a row the town database does not hold: one id per run, a dry run unless --apply, and it never deletes an open working, spawning, idle or stuck row, or one whose hook_bead is set.", Check: "the run prints deleted <id>: legacy town row removed; with --rig-row, an id absent from its rig database is an error that reads refusing <id>: not present in its rig database"},
	)
}
