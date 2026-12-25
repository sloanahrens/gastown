package attention

import (
	"fmt"
	"time"
)

// UpdateRollHeldItem returns the medium item for a roll the maintenance flag holds too long.
func UpdateRollHeldItem(holder, step string, held time.Duration) Item {
	if holder == "" {
		holder = "unknown"
	}
	if step == "" {
		step = "not recorded"
	}
	return Item{
		Key:      "update-roll-held:maintenance",
		Kind:     KindUpdateRollHeld,
		Severity: SeverityMedium,
		Summary: fmt.Sprintf("no update roll can start: the maintenance flag is held by %s, running step %s, for %s",
			holder, step, held),
	}
}
