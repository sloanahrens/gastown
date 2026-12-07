package daemon

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	agentconfig "github.com/steveyegge/gastown/internal/config"
)

// librarySeedBlocked returns why the cache claim libraries cannot be seeded, or
// "" when they can: profiles are the town's sandbox profiles, active reports
// whether the disk_maintenance patrol is on, and mode is its resolved mode. The
// seed needs both an active patrol and apply mode, so this names the profiles
// that ask for a seed and the setting that stops it, checked in the order the
// seed meets them.
//
// Nothing calls it yet (the alert is a later bead).
func librarySeedBlocked(profiles map[string]agentconfig.SandboxProfile, active bool, mode string) string {
	var seeder []string
	for _, name := range slices.Sorted(maps.Keys(profiles)) {
		profile := profiles[name]
		if profile.Driver == agentconfig.SandboxDriverKubernetes && profile.KubernetesCacheClaim != "" && profile.CacheLibraries != nil {
			seeder = append(seeder, name)
		}
	}
	if len(seeder) == 0 || (active && mode == agentconfig.DiskMaintenanceModeApply) {
		return ""
	}
	if !active {
		return fmt.Sprintf("the sandbox profiles %s set cache_libraries, but nothing seeds them: patrols.disk_maintenance is not active", strings.Join(seeder, ", "))
	}
	return fmt.Sprintf("the sandbox profiles %s set cache_libraries, but nothing seeds them: patrols.disk_maintenance.mode is %q", strings.Join(seeder, ", "), mode)
}
