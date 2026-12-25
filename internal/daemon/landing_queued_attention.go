package daemon

import (
	"fmt"
	"sort"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

// landingQueuedEntry is one landing past alarm_after waiting for a runner.
type landingQueuedEntry struct {
	bead   string
	runner string
	since  time.Time
}

// landingQueuedItems returns one low-severity item per runner in runner name
// order, keyed "landing-queued:<runner>"; no entries give no items.
func landingQueuedItems(entries []landingQueuedEntry) []attention.Item {
	counts := make(map[string]int)
	var runners []string
	for _, e := range entries {
		if counts[e.runner] == 0 {
			runners = append(runners, e.runner)
		}
		counts[e.runner]++
	}
	sort.Strings(runners)
	var out []attention.Item
	for _, runner := range runners {
		out = append(out, attention.Item{
			Key:      "landing-queued:" + runner,
			Kind:     attention.KindLandingQueued,
			Severity: attention.SeverityLow,
			Summary:  fmt.Sprintf("%d landings past alarm_after waiting for the %s runner", counts[runner], runner),
		})
	}
	return out
}
