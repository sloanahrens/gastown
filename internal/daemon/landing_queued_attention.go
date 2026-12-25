package daemon

import (
	"fmt"
	"sort"
	"strings"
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
// order, keyed "landing-queued:<runner>" regardless of count or wait, naming
// the longest wait from since to now and up to five beads on that runner,
// longest waiting first; no entries give no items.
func landingQueuedItems(entries []landingQueuedEntry, now time.Time) []attention.Item {
	byRunner := make(map[string][]landingQueuedEntry)
	var runners []string
	for _, e := range entries {
		if len(byRunner[e.runner]) == 0 {
			runners = append(runners, e.runner)
		}
		byRunner[e.runner] = append(byRunner[e.runner], e)
	}
	sort.Strings(runners)
	var out []attention.Item
	for _, runner := range runners {
		queued := byRunner[runner]
		sort.Slice(queued, func(i, j int) bool {
			if queued[i].since.Equal(queued[j].since) {
				return queued[i].bead < queued[j].bead
			}
			return queued[i].since.Before(queued[j].since)
		})
		longest := int(now.Sub(queued[0].since).Minutes())
		shown := queued[:min(len(queued), 5)]
		ids := make([]string, len(shown))
		for i, e := range shown {
			ids[i] = e.bead
		}
		out = append(out, attention.Item{
			Key:      "landing-queued:" + runner,
			Kind:     attention.KindLandingQueued,
			Severity: attention.SeverityLow,
			Summary:  fmt.Sprintf("%d landings past alarm_after waiting for the %s runner, longest %dm: %s", len(queued), runner, longest, strings.Join(ids, ", ")),
		})
	}
	return out
}
