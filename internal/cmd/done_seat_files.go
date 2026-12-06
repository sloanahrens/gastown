package cmd

import "github.com/steveyegge/gastown/internal/taskfile"

// fileModeSeatCwd reports whether cwd stands in a file-mode seat, whose gt done
// writes the outbox, never a bead (gt-cgtvb8). It reads the marker
// runDoneFileMode reads; an errored or empty lookup answers false, so a host
// session keeps the dolt path.
func fileModeSeatCwd(cwd string) bool {
	root, err := taskfile.FindSeatRoot(cwd)
	return err == nil && root != ""
}
