package attention

import (
	"fmt"
	"time"
)

// desktopPruneStaleAfter is the age past which the last good Docker Desktop
// cleanup raises the item (gt-xweapi).
const desktopPruneStaleAfter = 72 * time.Hour

// DesktopPruneItems returns one low host-desktop-prune item for a failed
// cleanup, carrying failure, for no completed cleanup, or for a last good
// cleanup more than 72 hours before now (gt-xweapi).
func DesktopPruneItems(failure string, lastGood, now time.Time) []Item {
	if failure != "" {
		return []Item{desktopPruneItem(fmt.Sprintf(
			"Docker Desktop cleanup failed: %s; Docker Desktop is not being cleaned", failure))}
	}
	if lastGood.IsZero() {
		return []Item{desktopPruneItem(
			"no Docker Desktop cleanup has completed; Docker Desktop is not being cleaned")}
	}
	if age := now.Sub(lastGood); age > desktopPruneStaleAfter {
		return []Item{desktopPruneItem(fmt.Sprintf(
			"last Docker Desktop cleanup completed %s ago; Docker Desktop is not being cleaned",
			age.Truncate(time.Minute)))}
	}
	return nil
}

// desktopPruneItem is the one item every Docker Desktop cleanup condition
// raises, keyed by its rule (gt-xweapi).
func desktopPruneItem(summary string) Item {
	return Item{
		Key:      RuleHostDesktopPrune,
		Kind:     KindHostDesktopPrune,
		Severity: SeverityLow,
		Summary:  summary,
	}
}
