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

// tierSweepUnitFor returns a unit's sweep bead by unit label first, else by the
// bare unit name for a bead filed before the label. ok is false if neither.
func tierSweepUnitFor(byUnit map[string]tierSweepUnitBead, rig, tier, unit string) (tierSweepUnitBead, bool) {
	if b, ok := byUnit[tierSweepUnitLabel(rig, tier, unit)]; ok {
		return b, true
	}
	b, ok := byUnit[unit]
	return b, ok
}
