package cmd

import (
	"fmt"
	"os"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/backend"
	"github.com/steveyegge/gastown/internal/beads/trackerclient"
)

// RegisterTrackerOpener makes the tracker opener the process default (hq-ft8uu).
// The gt binary calls it once at start; package tests do not, so they keep bd.
func RegisterTrackerOpener() {
	registerTrackerOpener(beads.RegisterTrackerOpener, os.Getenv)
}

// registerTrackerOpener hands register the opener that reads getenv.
func registerTrackerOpener(register func(beads.TrackerOpener), getenv func(string) string) {
	register(newTrackerOpener(getenv))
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
