package attention

import (
	"fmt"
	"slices"
	"strings"
)

// OutboxUnfiled is one seat's run of consecutive outbox poll failures: the
// seat and rig, the bead the lost escalation named, the cause filing gave and
// the count of failed polls (gt-xpcgzb).
type OutboxUnfiled struct {
	Seat  string
	Rig   string
	Bead  string
	Cause string
	Count int
}

// outboxUnfiledAfter is the consecutive failure count at which an item rises.
// The poll runs at the outbox poll's interval, ten minutes by default, and a
// seat does not live past the interval following its second failure, so waiting
// for a third poll would raise the item too late (gt-xpcgzb).
const outboxUnfiledAfter = 2

// OutboxUnfiledItems returns one high item per seat whose outbox request has
// failed to file on at least outboxUnfiledAfter consecutive polls, sorted by
// seat. A seat below the threshold raises nothing, and the cause is used as
// given (gt-xpcgzb).
func OutboxUnfiledItems(fails []OutboxUnfiled) []Item {
	var items []Item
	for _, f := range fails {
		if f.Count < outboxUnfiledAfter {
			continue
		}
		items = append(items, Item{
			Key:      RuleOutboxUnfiled + ":" + f.Seat,
			Kind:     KindOutboxUnfiled,
			Severity: SeverityHigh,
			Rig:      f.Rig,
			Summary:  fmt.Sprintf("seat %s: its escalation about %s has not been filed for %d polls: %s", f.Seat, f.Bead, f.Count, f.Cause),
		})
	}
	slices.SortFunc(items, func(a, b Item) int { return strings.Compare(a.Key, b.Key) })
	return items
}
