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

// hostLoad reads the node's one-minute load from the host.
func hostLoad(ctx context.Context) *float64 {
	return loadFirst(hoststat.SampleLoad(ctx))
}

// loadFirst returns the one-minute reading of a host sample. A missing reading
// stays nil: it is unmeasured, not zero.
func loadFirst(load1, _, _ *float64) *float64 {
	return load1
}

// loadReader returns the reader the load-history step uses: the loadSample
// seam when a test sets one, otherwise the host's reader.
func (d *Daemon) loadReader() func(context.Context) *float64 {
	if d.loadSample != nil {
		return d.loadSample
	}
	return hostLoad
}

// recordLoadSample reads the node's one-minute load and appends it to the
// town's load history at the daemon clock's time. A failed append is logged
// and the heartbeat carries on: the trend misses one sample and nothing else
// is held.
func (d *Daemon) recordLoadSample() {
	load := d.loadReader()(context.Background())
	at := d.clk().Now()
	if err := appendTownLoad(d.config.TownRoot, at, load); err != nil {
		d.logger.Printf("Warning: failed to append load history: %v", err)
	}
}
