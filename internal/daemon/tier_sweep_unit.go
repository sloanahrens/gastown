package daemon

import (
	"crypto/sha256"
	"fmt"
)

const tierSweepUnitLabelPrefix = "sweep-unit:"

// tierSweepUnitLabel keys one failing unit of a rig's tier; the tier stays in the clear and the digest keeps whitespace and slashes out of the label.
func tierSweepUnitLabel(rig, tier, unit string) string {
	sum := sha256.Sum256([]byte(rig + "\x00" + tier + "\x00" + unit))
	return tierSweepUnitLabelPrefix + tier + ":" + fmt.Sprintf("%x", sum)[:10]
}
