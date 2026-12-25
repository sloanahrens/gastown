package daemon

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

// landingQueuedPrefix keys every landing-queued item, so a failed read keeps only them (gt-k4xkmx).
const landingQueuedPrefix = "landing-queued:"

// landingQueuedEntry is one landing past alarm_after waiting for a runner.
type landingQueuedEntry struct {
	bead   string
	runner string
	since  time.Time
}

// landingQueuedRecord is the set of landings queued now, safe for several
// landing workers at once; it is in memory only (gt-56w8tv).
type landingQueuedRecord struct {
	mu      sync.Mutex
	entries map[string]landingQueuedEntry
}

// add records bead waiting for runner since; a bead already recorded keeps
// its first entry and since, so a repeated add never resets its wait.
func (r *landingQueuedRecord) add(bead, runner string, since time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.entries[bead]; ok {
		return
	}
	if r.entries == nil {
		r.entries = make(map[string]landingQueuedEntry)
	}
	r.entries[bead] = landingQueuedEntry{bead: bead, runner: runner, since: since}
}

// remove drops bead once its landing drains; an unknown bead changes nothing.
func (r *landingQueuedRecord) remove(bead string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.entries, bead)
}

// items returns the attention items for the queued landings at now.
func (r *landingQueuedRecord) items(now time.Time) []attention.Item {
	r.mu.Lock()
	defer r.mu.Unlock()
	entries := make([]landingQueuedEntry, 0, len(r.entries))
	for _, e := range r.entries {
		entries = append(entries, e)
	}
	return landingQueuedItems(entries, now)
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
			Key:      landingQueuedPrefix + runner,
			Kind:     attention.KindLandingQueued,
			Severity: attention.SeverityLow,
			Summary:  fmt.Sprintf("%d landings past alarm_after waiting for the %s runner, longest %dm: %s", len(queued), runner, longest, strings.Join(ids, ", ")),
		})
	}
	return out
}

// landingQueuedOwned picks the landing-queued items out of the previous items a
// failed read keeps: the kind and the key prefix both have to match (gt-k4xkmx).
func landingQueuedOwned(it attention.Item) bool {
	return it.Kind == attention.KindLandingQueued && strings.HasPrefix(it.Key, landingQueuedPrefix)
}

// collectLandingQueued returns the record's items at this tick's time. The
// record is the daemon's own memory, so the read cannot fail (gt-k4xkmx).
func (s *attentionSources) collectLandingQueued(context.Context) ([]attention.Item, error) {
	return s.d.landingQueued.items(s.now), nil
}
