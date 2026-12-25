package daemon

import (
	"context"
	"fmt"
	"sort"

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
		Summary: fmt.Sprintf("%s: the last %d gate runs were over the tier bar; tier %.0fs, %s, pole %s %.0fs",
			rig, gateSlowWindow, newest.TierS, gateSlowLoad1(last), pole, newest.PoleS),
	}}
}

// gateSlowLoad1 names the median Load1 of the judged runs that carry one, or
// the mean when two do, with no decimals; "load1 unread" when none do.
func gateSlowLoad1(runs []land.GateRun) string {
	var loads []float64
	for _, r := range runs {
		if r.Load1 != nil {
			loads = append(loads, *r.Load1)
		}
	}
	if len(loads) == 0 {
		return "load1 unread"
	}
	sort.Float64s(loads)
	mid := loads[len(loads)/2]
	if len(loads)%2 == 0 {
		mid = (loads[len(loads)/2-1] + mid) / 2
	}
	return fmt.Sprintf("median load1 %.0f", mid)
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
