package daemon

import (
	"context"
	"fmt"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/land"
)

// gateSlowWindow is how many of a rig's newest gate runs must all be over the
// tier bar before the queue says so (gt-023r2e).
const (
	gateSlowWindow = 3
	gateSlowPrefix = "gate-slow:" // keys every gate-slow item, so a failed read keeps only them
)

// gateSlowItems returns rig's gate-slow item, or none. It holds when the rig's
// last gateSlowWindow runs were all over their tier bar. runs is in log order,
// oldest first. The item names the newest run's pole package and tier seconds.
func gateSlowItems(runs []land.GateRun, rig string) []attention.Item {
	var mine []land.GateRun
	for _, r := range runs {
		if r.Rig == rig {
			mine = append(mine, r)
		}
	}
	if len(mine) < gateSlowWindow {
		return nil
	}
	last := mine[len(mine)-gateSlowWindow:]
	for _, r := range last {
		if !r.Over {
			return nil
		}
	}
	newest := last[len(last)-1]
	pole := newest.PolePkg
	if pole == "" {
		pole = "unknown"
	}
	return []attention.Item{{
		Kind:     attention.KindGateSlow,
		Key:      gateSlowPrefix + rig,
		Severity: attention.SeverityMedium,
		Rig:      rig,
		Summary: fmt.Sprintf("%s: the last %d gate runs were over the tier bar; tier %.0fs, pole %s %.0fs",
			rig, gateSlowWindow, newest.TierS, pole, newest.PoleS),
	}}
}

// collectGateSlow raises the gate-slow items of every rig the run log names. An
// unreadable log is the error, so collectAttention keeps the previous items and
// logs it, rather than reading the log as no slow gate.
func (s *attentionSources) collectGateSlow(_ context.Context) ([]attention.Item, error) {
	runs, _, err := land.ReadGateRuns(s.d.config.TownRoot)
	if err != nil {
		return nil, err
	}
	var out []attention.Item
	seen := make(map[string]bool)
	for _, r := range runs {
		if !seen[r.Rig] {
			seen[r.Rig] = true
			out = append(out, gateSlowItems(runs, r.Rig)...)
		}
	}
	return out, nil
}
