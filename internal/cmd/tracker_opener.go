package cmd

import (
	"fmt"
	"os"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/backend"
	"github.com/steveyegge/gastown/internal/beads/trackerclient"
)

// The gt binary registers the tracker opener at start, so a beads call on a rig
// whose route names the tracker goes to the tracker (hq-ft8uu). The opener
// reads TRACKER_URL and the token from the environment on each call, so a
// missing setting is that call's error.
func init() {
	beads.RegisterTrackerOpener(newTrackerOpener(os.Getenv))
}

// newTrackerOpener returns the opener that backend.Open builds with getenv. The
// caller asks it only for tracker rigs. backend.Open answers a Dolt store for a
// directory its route lookup does not match, so any store that is not the
// tracker client is an error here, never used.
func newTrackerOpener(getenv func(string) string) beads.TrackerOpener {
	return func(townRoot, beadsDir string) (beads.TrackerStore, error) {
		st, err := backend.Open(townRoot, beadsDir, backend.FromEnv(getenv))
		if err != nil {
			return nil, err
		}
		tc, ok := st.(*trackerclient.Client)
		if !ok {
			return nil, fmt.Errorf("tracker opener: %s did not open on the tracker, it opened %T", beadsDir, st)
		}
		return tc, nil
	}
}
