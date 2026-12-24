package attention

import "strings"

// BirdDirectiveItem returns the low item for one bird that has not proved it read
// the current build rules (gt-0r15s5). bird is a staleBirdProofs entry. Each bird
// has its own key, so acknowledging one never hides another.
func BirdDirectiveItem(bird string) Item {
	name, unreadable := strings.CutSuffix(bird, " (updated_at unreadable)")
	item := Item{
		Key:      "bird-directives:" + name,
		Kind:     KindBirdDirectives,
		Severity: SeverityLow,
		Summary:  name + " has not proved it read the current build rules",
	}
	if unreadable {
		item.Key += ":unreadable"
		item.Summary += ": its updated_at is unreadable"
	}
	return item
}
