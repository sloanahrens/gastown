package cmd

import (
	"fmt"
	"io"

	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/style"
)

// removeNukedSeatSandbox removes the sandbox a nuked seat held and its registry
// record, failing closed: a removal error stops the nuke unless --force and
// --acknowledge-unpreserved are both given, the override a refused preserve push
// takes, because the sandbox may hold the seat's only unpushed commits. remove
// is the injection seam; nil is polecat.RemoveStoppedSandbox over townRoot,
// which pushes those commits before it deletes and does nothing with no record.
// The nuke calls this step after its preserve step and before it burns the
// molecule or removes the worktree.
func removeNukedSeatSandbox(remove func(sessionID string) error, townRoot, rigName, polecatName, sessionName string,
	force, acknowledged bool, out io.Writer) error {
	if remove == nil {
		remove = func(sessionID string) error {
			return polecat.RemoveStoppedSandbox(townRoot, sessionID, nil, nil)
		}
	}
	if err := remove(sessionName); err != nil {
		if blocker := preserveFailureBlocker(rigName, polecatName, force, acknowledged, err); blocker != nil {
			return blocker
		}
		fmt.Fprintf(out, "  %s could not remove the sandbox of session %s: %v\n"+
			"  %s proceeding under --force with %s — the sandbox and its record are left behind\n",
			style.Error.Render("✗"), sessionName, err, style.Warning.Render("⚠"), NukeAcknowledgeUnpreservedFlag)
	}
	return nil
}
