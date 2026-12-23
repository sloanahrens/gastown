package daemon

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/backend"
	"github.com/steveyegge/gastown/internal/landworker"
)

// Fails the build if backend.Store drops a RetryInner method.
var _ landworker.RetryInner = backend.Store(nil)

// LandingBeadStore is the landing worker's store for a rig: the tracker store
// for a tracker rig, else bd. A tracker rig never falls back to bd (gt-oraj3).
func LandingBeadStore(townRoot, rigName, rigPath string, getenv func(string) string, open func(townRoot, beadsDir string, cfg backend.Config) (backend.Store, error)) (landworker.RetryInner, error) {
	onTracker, err := beads.RigOnTracker(townRoot, rigName)
	if err != nil {
		return nil, err
	}
	if !onTracker {
		return beads.NewWithBeadsDir(rigPath, beads.ResolveBeadsDir(rigPath)), nil
	}
	store, err := open(townRoot, beads.ResolveBeadsDir(rigPath), backend.FromEnv(getenv))
	if err != nil {
		return nil, fmt.Errorf("landing worker: rig %s is on the tracker, and its tracker store did not open: %w", rigName, err)
	}
	return store, nil
}
