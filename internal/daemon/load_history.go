package daemon

import (
	"context"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/hoststat"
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

// recordLoadSample reads the node's one-minute load and appends it to the
// town's load history at the daemon clock's time. The reading comes from the
// loadSample seam, or from hoststat.SampleLoad when no test replaces it. A
// failed append is logged and the heartbeat carries on: the trend misses one
// sample and nothing else is held.
func (d *Daemon) recordLoadSample() {
	read := d.loadSample
	if read == nil {
		read = func(ctx context.Context) *float64 {
			load1, _, _ := hoststat.SampleLoad(ctx)
			return load1
		}
	}
	load := read(context.Background())
	at := d.clk().Now()
	if err := appendTownLoad(d.config.TownRoot, at, load); err != nil {
		d.logger.Printf("Warning: failed to append load history: %v", err)
	}
}
