package daemon

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// tierSweepTrialLineRE is the race trial's result line in a race tier's note,
// which joins other notes with "; ". The not-due and stamp lines have no counts.
var tierSweepTrialLineRE = regexp.MustCompile(`(?:^|; )tier-sweep: race: integration-tagged trial: [0-9]+s, peak memory [0-9]+ bytes, passed=[0-9]+ failed=([0-9]+)(?: failed: ([^;]*))?`)

// tierSweepTrialResult reads the race trial's result line; ok is false when the
// note holds none. A count too large for an int reads as the largest.
func tierSweepTrialResult(note string) (failed int, names string, ok bool) {
	m := tierSweepTrialLineRE.FindStringSubmatch(note)
	if m == nil {
		return 0, "", false
	}
	failed, err := strconv.Atoi(m[1])
	if err != nil {
		failed = math.MaxInt
	}
	return failed, strings.TrimSpace(m[2]), true
}

// tierSweepTrialAlert raises or clears the race trial's alert from the race
// tier's result line. The trial changes no verdict, so this alert is where a
// data race it finds is seen.
func (d *Daemon) tierSweepTrialAlert(spec sweeprunner.Spec, res sweeprunner.Result) {
	for _, tier := range res.Tiers {
		if tier.Tier != "race" {
			continue
		}
		failed, names, ok := tierSweepTrialResult(tier.Note)
		if !ok {
			return
		}
		key := "race-trial-failed:" + spec.Rig
		if failed == 0 {
			d.clearAlerts("race trial reports no failed package on "+spec.Rig, key)
			return
		}
		if names == "" {
			names = "names not reported"
		}
		d.escalateAlert(key, "tier_sweep", fmt.Sprintf("race trial on %s at %s: %d failed package(s): %s. The failure changed no verdict; it may be a data race, so file a fix bead for it. Logs: %s",
			spec.Rig, shortSHA(spec.SHA), failed, names, spec.OutDir))
		return
	}
}
