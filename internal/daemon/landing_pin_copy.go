package daemon

import (
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/land"
)

// wirePinCopy gives a rig the pin copy switch: when the config lists the rig
// with clean trust paths, the Lander gets a PinCopySettings holding the paths
// PinCopyFor copies. A rig not listed, a nil config and an empty or unclean
// trust list keep the Lander exactly as built (dv-2t4cs).
func (d *Daemon) wirePinCopy(rig string, cfg *config.LandingWorkerConfig, l *land.Lander) {
	on, trustPaths := cfg.PinCopyFor(rig)
	if !on {
		return
	}
	l.PinCopy = &land.PinCopySettings{TrustPaths: trustPaths}
	d.logger.Printf("landing_worker: %s: pin copy on (%d trust paths)", rig, len(trustPaths))
}
