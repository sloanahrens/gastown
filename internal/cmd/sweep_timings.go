package cmd

import (
	"io"

	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// executeSweepTimings writes one run's timing lines to out unchanged and names the
// run on errOut. An empty run takes the rig's newest run that recorded timings.
// A config or read error is returned before out is written.
func executeSweepTimings(out, errOut io.Writer, cfg *daemon.DaemonPatrolConfig, rig, run string) error {
	root, err := sweepOutputRoot(cfg)
	if err != nil {
		return err
	}
	var data []byte
	if run == "" {
		run, data, err = sweeprunner.LatestRunTimings(root, rig)
	} else {
		data, err = sweeprunner.ReadRunTimings(root, rig, run)
	}
	if err != nil {
		return err
	}
	return printSweepTimings(out, errOut, run, data)
}
