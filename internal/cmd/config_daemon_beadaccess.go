package cmd

import (
	"fmt"
	"maps"
	"slices"

	"github.com/steveyegge/gastown/internal/config"
)

// refuseBeadAccessChange refuses a changed bead_access while an unpinned seat
// with cap above 0 runs on that profile, naming the first such seat by Agent.
// A profile in one map only is no change; an empty value reads as files, the
// default WithDefaults fills.
func refuseBeadAccessChange(oldAccess, newAccess map[string]string, seats []config.Seat) error {
	for _, profile := range slices.Sorted(maps.Keys(newAccess)) {
		oldValue, inOld := oldAccess[profile]
		if !inOld {
			continue
		}
		oldMode, newMode := beadAccessMode(oldValue), beadAccessMode(newAccess[profile])
		if oldMode == newMode {
			continue
		}
		first := -1
		for i, s := range seats {
			if s.Cap > 0 && !s.PinnedOnly && s.Sandbox == profile && (first < 0 || s.Agent < seats[first].Agent) {
				first = i
			}
		}
		if first >= 0 {
			return fmt.Errorf("sandbox profile %q: bead_access changes from %q to %q while seat %q takes ordinary beads on it; set the seat's cap to 0 or make it pinned_only first", profile, oldMode, newMode, seats[first].Agent)
		}
	}
	return nil
}

// beadAccessMode reads an unset bead_access as config.SandboxBeadAccessDefault,
// the mode WithDefaults fills (gt-dy02ob).
func beadAccessMode(value string) string {
	if value == "" {
		return config.SandboxBeadAccessDefault
	}
	return value
}
