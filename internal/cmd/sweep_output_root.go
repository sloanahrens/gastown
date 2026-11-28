package cmd

import (
	"errors"

	"github.com/steveyegge/gastown/internal/daemon"
)

// sweepOutputRoot returns the directory the daemon puts each cluster sweep
// run's output under. An unset level of that path is an error naming it.
func sweepOutputRoot(cfg *daemon.DaemonPatrolConfig) (string, error) {
	switch {
	case cfg == nil:
		return "", errors.New("sweep output root: the daemon config is nil")
	case cfg.Patrols == nil:
		return "", errors.New("sweep output root: patrols is nil")
	case cfg.Patrols.TierSweep == nil:
		return "", errors.New("sweep output root: patrols.tier_sweep is nil")
	case cfg.Patrols.TierSweep.Runner == nil:
		return "", errors.New("sweep output root: patrols.tier_sweep.runner is nil")
	case cfg.Patrols.TierSweep.Runner.OutputRoot == "":
		return "", errors.New("sweep output root: patrols.tier_sweep.runner.output_root is empty")
	}
	return cfg.Patrols.TierSweep.Runner.OutputRoot, nil
}
