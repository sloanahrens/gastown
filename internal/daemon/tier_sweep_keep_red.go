package daemon

import (
	"path/filepath"
	"strconv"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// sweepRunKeepName names a finished RED run's directory once it is kept aside:
// the run's id, then "-red", then the finish time in Unix seconds, so a rerun
// of the same commit cannot take its logs (gt-5lr9k8).
func sweepRunKeepName(runID string, finished time.Time) string {
	return runID + "-red" + strconv.FormatInt(finished.Unix(), 10)
}

// resultHasRed reports whether any tier of res judged RED. A summary that does
// not parse counts as RED: an unreadable verdict is not proof of green.
func resultHasRed(res sweeprunner.Result) bool {
	for _, tier := range res.Tiers {
		parsed := parseTierSweepSummaries(tier.Summary)
		if len(parsed) == 0 {
			return true
		}
		for _, r := range parsed {
			if r.Verdict == tierSweepRed {
				return true
			}
		}
	}
	return false
}

// tierSweepKeepRedRun moves a RED run's output directory aside under its kept
// name, so the logs that name the failing test outlive a rerun. A failed move
// is logged and returned: it never stops the fresh run.
func (d *Daemon) tierSweepKeepRedRun(spec sweeprunner.Spec, res sweeprunner.Result, move func(from, to string) error) {
	if !resultHasRed(res) {
		return
	}
	to := filepath.Join(filepath.Dir(spec.OutDir), sweepRunKeepName(spec.RunID, res.Finished))
	if err := move(spec.OutDir, to); err != nil {
		d.logger.Printf("tier_sweep: %s: keeping the RED run for %s failed: %v", spec.Rig, shortSHA(spec.SHA), err)
		return
	}
	d.logger.Printf("tier_sweep: %s: kept the RED run for %s at %s", spec.Rig, shortSHA(spec.SHA), to)
}
