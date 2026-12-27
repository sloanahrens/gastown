package attention

import (
	"fmt"
	"time"
)

// SweepHoldNoticeItem returns the medium item for a sweep hold that is set, with its owner, reason and end time, or unreadable.
func SweepHoldNoticeItem(owner, reason string, until time.Time, readErr error) Item {
	summary := fmt.Sprintf("a person's sweep hold is set until %s: owner %s, reason %s", until.Format(time.RFC3339), owner, reason)
	if readErr != nil {
		summary = fmt.Sprintf("a person's sweep hold record cannot be read: %v", readErr)
	}
	return Item{Key: "sweep-held:sitting", Kind: KindSweepHeld, Severity: SeverityMedium, Summary: summary}
}
