package attention

import (
	"fmt"
	"time"
)

// UpdateRollHoldNoticeItem returns the medium item for a roll hold past the notice bound or unreadable, with owner, reason and age.
func UpdateRollHoldNoticeItem(owner, reason string, age time.Duration, readErr error) Item {
	summary := fmt.Sprintf("a person's roll hold has sat for %s: owner %s, reason %s", age, owner, reason)
	if readErr != nil {
		summary = fmt.Sprintf("a person's roll hold record cannot be read: %v; update rolls stay held", readErr)
	}
	return Item{Key: "update-roll-held:sitting", Kind: KindUpdateRollHeld, Severity: SeverityMedium, Summary: summary}
}
