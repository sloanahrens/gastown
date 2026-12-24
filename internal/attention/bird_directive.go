package attention

import (
	"fmt"
	"slices"
	"strings"
)

// BirdDirectiveItem returns the one low item for birds that have not proved they
// read the current build rules (gt-0r15s5); no birds, no item.
func BirdDirectiveItem(birds []string) (Item, bool) {
	if len(birds) == 0 {
		return Item{}, false
	}
	names := slices.Sorted(slices.Values(birds))
	return Item{
		Key:      "bird-directives",
		Kind:     KindBirdDirectives,
		Severity: SeverityLow,
		Summary: fmt.Sprintf("%d birds have not proved they read the current build rules: %s",
			len(names), strings.Join(names, ", ")),
	}, true
}
