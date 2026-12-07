package attention

import "fmt"

// SchedulerStoreItems returns one medium scheduler-store-unreadable item for
// each store directory the scheduler skipped, keyed by the rule and the
// directory so two skipped stores reconcile apart (gt-janll6). With no skipped
// store it returns none.
func SchedulerStoreItems(skipped []string) []Item {
	items := make([]Item, 0, len(skipped))
	for _, dir := range skipped {
		items = append(items, Item{
			Key:      RuleSchedulerStoreUnreadable + ":" + dir,
			Kind:     KindSchedulerStoreUnreadable,
			Severity: SeverityMedium,
			Summary:  fmt.Sprintf("scheduler skipped the store at %s: its directory could not be read", dir),
		})
	}
	return items
}
