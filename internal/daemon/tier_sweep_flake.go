package daemon

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/beads"
)

// tierSweepRecordFlakes moves each flaked tier's open sweep bead off the red
// label, so the GREEN close that follows never closes it (gt-72kqkn). A
// claimed bead gets the comment only; a refused write is logged, and the loop goes on.
func (d *Daemon) tierSweepRecordFlakes(rig, sha string, flaked []string) {
	bd := d.tierSweepBeads(rig)
	if len(flaked) == 0 || bd == nil {
		return
	}
	for _, tier := range flaked {
		open, err := tierSweepOpenBeads(bd, rig, tier)
		if err != nil {
			d.logger.Printf("tier_sweep: %s: listing %s beads for the %s tier, leaving its flake unrecorded: %v", rig, tierSweepRedLabel, tier, err)
			continue
		}
		for name, b := range open {
			text := fmt.Sprintf("flake: the %s tier was RED at %s and GREEN on a rerun of the same commit; this is an intermittent failure; the bead stays open for a person, and the RED run's logs are kept beside the run directory under the -red name", tier, shortSHA(sha))
			if err := bd.AddComment(b.id, text); err != nil {
				d.logger.Printf("tier_sweep: %s: commenting on %s (%s %s): %v", rig, b.id, tier, name, err)
			}
			if b.claimed {
				continue
			}
			if err := bd.Update(b.id, beads.UpdateOptions{AddLabels: []string{tierSweepFlakeLabel}, RemoveLabels: []string{tierSweepRedLabel}}); err != nil {
				d.logger.Printf("tier_sweep: %s: moving %s to %s (%s %s): %v", rig, b.id, tierSweepFlakeLabel, tier, name, err)
			}
		}
	}
}
