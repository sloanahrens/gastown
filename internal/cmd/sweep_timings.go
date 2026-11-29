package cmd

import (
	"io"

	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// executeSweepTimings writes one named run's timing lines to out unchanged and
// names the run on errOut. A config or read error is returned before out is written.
func executeSweepTimings(out, errOut io.Writer, cfg *daemon.DaemonPatrolConfig, rig, run string) error {
	root, err := sweepOutputRoot(cfg)
	if err != nil {
		return err
	}
	data, err := sweeprunner.ReadRunTimings(root, rig, run)
	if err != nil {
		return err
	}
	return printSweepTimings(out, errOut, run, data)
}
