package cmd

import (
	"strings"

	"github.com/steveyegge/gastown/internal/polecat"
)

// liveSeatCounter answers the cap's question about the polecat directory name:
// does it hold a live seat? True counts the directory against the cap.
type liveSeatCounter func(polecatName string) bool

// newLiveSeatCounter builds the cap's seat question for one rig. mgr is the
// polecat manager the sling already opened; the sling path never passes nil
// (openSlingRig fails instead), and a nil manager counts the seat rather than
// panicking. sessionName names a directory's session (which is also its
// sandbox's name), and probe tells a sandbox seat from a host seat and asks the
// gateway whether that sandbox still exists.
//
// A directory counts unless every read agrees it is a sandbox seat whose
// sandbox is gone: a seat whose intent record names no agent, a seat the probe
// cannot classify, and a gateway that did not answer all count. Only the
// gateway's affirmative "gone" (polecat.SandboxSeatGitState's live source) does
// not: a sandbox seat's directory is a seed worktree the sandbox never writes
// to, so nothing live is left behind it (gt-xlazq).
//
// mgr.SeatFields answers the seat's agent from its intent record alone, and no
// agent bead is read. A record that cannot be read returns true without asking
// the probe.
func newLiveSeatCounter(mgr *polecat.Manager, sessionName func(polecatName string) string,
	probe sandboxSeatProbe) liveSeatCounter {
	return func(name string) bool {
		if mgr == nil || probe == nil {
			return true
		}
		fields, err := mgr.SeatFields(name, nil)
		if err != nil || fields == nil {
			return true
		}
		state, sandboxed := probe(strings.TrimSpace(fields.Agent), sessionName(name))
		if !sandboxed {
			return true // a host seat is its directory
		}
		return state.Source != polecat.GitStateSourceLive
	}
}
