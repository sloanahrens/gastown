package cmd

import (
	"github.com/steveyegge/gastown/internal/polecat"
)

// recoveryHookHandedBack reports whether a hook the cleanup classifier blocks
// is one the nuke gate would clear: a handed-back hook on a paused seat
// (nukeHookDisposition), not work still held. Reading the blocker as live work
// keeps a paused seat whose hook went back to the queue stuck forever.
//
// classified is the cleanup classifier's reading of the same hookBead. An
// already-safe reading is not a handback, and an empty reference names no bead
// to hand back (nukeHookDisposition reads an empty hook as safe). A nil reader
// and a failed lookup reach nukeHookDisposition, which keeps its blocker.
func recoveryHookHandedBack(bd issueShower, hookBead, agentState string, classified polecat.HookBeadDisposition) bool {
	if classified.Safe || hookBead == "" {
		return false
	}
	return nukeHookDisposition(bd, hookBead, agentState).Safe
}
