package attention

import (
	"fmt"
	"slices"
	"strings"
)

type OutboxApplyFailed struct {
	Seat  string
	Rig   string
	Bead  string
	Cause string
	Count int
}

// OutboxApplyFailedItems returns one high item per failed seat, sorted (gt-hiu6h7).
func OutboxApplyFailedItems(fails []OutboxApplyFailed) []Item {
	var items []Item
	for _, f := range fails {
		items = append(items, Item{
			Key:      RuleOutboxApplyFailed + ":" + f.Seat,
			Kind:     KindOutboxApplyFailed,
			Severity: SeverityHigh,
			Rig:      f.Rig,
			Summary:  fmt.Sprintf("seat %s: the outbox result for %s was not applied (%d failed passes): %s", f.Seat, f.Bead, f.Count, f.Cause),
		})
	}
	slices.SortFunc(items, func(a, b Item) int { return strings.Compare(a.Key, b.Key) })
	return items
}
