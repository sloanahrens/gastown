package daemon

import (
	"errors"
	"fmt"
	"io/fs"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// tierSweepRunLost reports whether an earlier cycle's sweep run left no result:
// the run was adopted, and the read after its Job ended found no result file.
// A cycle records such a run as lost instead of a RED result (gt-g2e172).
func tierSweepRunLost(adopted bool, readErr error) bool {
	return adopted && errors.Is(readErr, fs.ErrNotExist)
}

// tierSweepDropLostRun clears a lost run for relaunch: stop takes it down
// before the reset empties its output directory, then one line names the lost
// run. A failed reset is returned wrapped, with no relaunch line (gt-dmd79u).
func (d *Daemon) tierSweepDropLostRun(spec sweeprunner.Spec, stop func()) error {
	stop()
	if err := d.tierSweepResetRun(spec.OutDir); err != nil {
		return fmt.Errorf("dropping lost run %s for %s: %w", spec.RunID, spec.Rig, err)
	}
	d.logger.Printf("tier_sweep: %s: run %s was lost; launching it again", spec.Rig, spec.RunID)
	return nil
}
