package attention

import (
	"fmt"
	"time"
)

// beadTablePublishStaleAfter is the age past which the last good bead-table
// publish raises the item: the publisher runs daily, so 48 hours allows one
// missed day (gt-9twyk1).
const beadTablePublishStaleAfter = 48 * time.Hour

// BeadTablePublishItems returns one low host-bead-table-publish item for a
// failed publish, carrying failure, for no completed publish, or for a last
// good publish more than 48 hours before now (gt-9twyk1).
func BeadTablePublishItems(failure string, lastGood, now time.Time) []Item {
	if failure != "" {
		return []Item{beadTablePublishItem(fmt.Sprintf(
			"bead-table publisher failed: %s; the bead table is not being published to mango", failure))}
	}
	if lastGood.IsZero() {
		return []Item{beadTablePublishItem(
			"no bead-table publish has completed; the bead table is not being published to mango")}
	}
	if age := now.Sub(lastGood); age > beadTablePublishStaleAfter {
		return []Item{beadTablePublishItem(fmt.Sprintf(
			"last bead-table publish completed %s ago; the bead table is not being published to mango",
			age.Truncate(time.Minute)))}
	}
	return nil
}

// beadTablePublishItem is the one item every bead-table publish condition
// raises, keyed by its rule (gt-9twyk1).
func beadTablePublishItem(summary string) Item {
	return Item{
		Key:      RuleHostBeadTablePublish,
		Kind:     KindHostBeadTablePublish,
		Severity: SeverityLow,
		Summary:  summary,
	}
}
