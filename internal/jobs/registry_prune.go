package jobs

import (
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/jobledger"
)

// registryPruneName is the job ledger name the registry prune records its runs
// under (internal/cmd/update_images.go). internal/cmd imports this package, so
// the name is spelled here.
const registryPruneName = "registry_images_prune"

// registryPruneCadence is the interval the prune is due on: a day, as
// updateImagesPrunePeriod schedules it.
const registryPruneCadence = 24 * time.Hour

// registryPruneRows returns the prune's row once the run ledger holds a run under
// its name, and none before that. A ledger that cannot be read, or a town root it
// refuses, gives the row unknown and failed, as the disk maintenance row does.
// withLedger fills the row's last run, outcome, stats and next due.
func registryPruneRows(townRoot string, now time.Time) []Job {
	j := Job{Name: registryPruneName, Kind: config.DaemonStepPatrol, Cadence: registryPruneCadence}
	runs, err := readRegistryPruneRuns(townRoot)
	switch {
	case err != nil:
		j.State, j.Outcome = StateUnknown, OutcomeFailed
		return []Job{j}
	case len(runs) == 0:
		return nil
	}
	j.State = stateOf(j, false, false, now)
	return []Job{j}
}

// readRegistryPruneRuns returns the newest registry prune run in the ledger.
func readRegistryPruneRuns(townRoot string) ([]jobledger.Run, error) {
	ledger, err := jobledger.NewLedger(townRoot)
	if err != nil {
		return nil, err
	}
	return ledger.Tail(registryPruneName, 1)
}
