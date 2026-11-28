package daemon

import (
	"errors"

	"github.com/steveyegge/gastown/internal/hostprobe"
)

// errDesktopPruneNotPublished says the cleanup state exists only in the probe
// file the daemon reads in container mode; on the machine itself a nil field
// would read as a clean host, so the read fails with this (gt-e8mwdq).
var errDesktopPruneNotPublished = errors.New("the Docker Desktop cleanup state is published only in the probe file, which the daemon reads in container mode")

// DesktopPrune is the probe file's field; a refused file is an error, never a
// nil field that would read as a finished cleanup.
func (p fileHostProbes) DesktopPrune() (*hostprobe.Field[hostprobe.DesktopPrune], error) {
	pr, err := p.probes()
	if err != nil {
		return nil, err
	}
	return pr.DesktopPrune, nil
}

// DesktopPrune reports the cleanup state as unreadable on the machine itself (gt-twu13x).
func (systemHostProbes) DesktopPrune() (*hostprobe.Field[hostprobe.DesktopPrune], error) {
	return nil, errDesktopPruneNotPublished
}
