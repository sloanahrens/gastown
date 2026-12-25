package daemon

import "fmt"

// overrunUnreadSandbox refuses a git handle that cannot stand for a sandbox
// seat's work. A sandbox seat's work lives in its sandbox clone; a read through
// the host worktree or an unlabeled handle finds the host stub at main, clean,
// and would report a save that carried nothing out of the sandbox. A handle on
// the sandbox clone passes, and so does a host seat. An openshell seat on any
// other handle is an error, and so is a lookup that fails: the check never
// reads a sandbox seat as a host seat.
func (d *Daemon) overrunUnreadSandbox(g daemonGit, seat overrunSeat) error {
	if overrunWorktreeLabel(g) == overrunSandboxCloneLabel {
		return nil
	}
	_, sandboxed, err := (&patrolScanHost{d: d}).openshellSeat(seat.Rig, seat.Polecat)
	if err != nil {
		return fmt.Errorf("checking whether %s/%s is a sandbox seat: %w", seat.Rig, seat.Polecat, err)
	}
	if !sandboxed {
		return nil
	}
	return fmt.Errorf("sandbox seat %s/%s has no sandbox record, so the %s is not its sandbox clone: nothing was read from the sandbox",
		seat.Rig, seat.Polecat, overrunWorktreeLabel(g))
}
