package daemon

import (
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dashboard"
)

// appendTownLoad adds one node load reading, taken at at, to the town's load
// history, the file the dashboard reads for its load trend. A nil load is an
// unmeasured reading and writes nothing: a zero would read as an idle node.
// A failed append, including a reading the history refuses, is returned.
func appendTownLoad(townRoot string, at time.Time, load *float64) error {
	if load == nil {
		return nil
	}
	path := filepath.Join(constants.TownRuntimePath(townRoot), "dashboard-load.jsonl")
	return dashboard.AppendLoadSample(path, at, *load)
}
