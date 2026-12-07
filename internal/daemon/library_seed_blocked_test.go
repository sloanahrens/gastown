package daemon

import (
	"strings"
	"testing"

	agentconfig "github.com/steveyegge/gastown/internal/config"
)

// TestLibrarySeedBlocked pins when a profile with cache_libraries seeds
// nothing: the patrol off or its mode not apply says why, and a town with no
// seeder or an applying one says nothing.
func TestLibrarySeedBlocked(t *testing.T) {
	t.Parallel()
	libs := &agentconfig.SandboxCacheLibraries{Proxy: "http://forgejo:3000/go", Modules: []string{"gt.local/a"}}
	set := func(name string) map[string]agentconfig.SandboxProfile {
		return map[string]agentconfig.SandboxProfile{name: {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: "cache", CacheLibraries: libs}}
	}
	for _, tc := range []struct {
		name     string
		profiles map[string]agentconfig.SandboxProfile
		active   bool
		mode     string
		want     []string // substrings the sentence must hold; nil wants ""
	}{
		{"dry", set("polecat-default"), true, agentconfig.DiskMaintenanceModeDryRun,
			[]string{"polecat-default", "patrols.disk_maintenance.mode", agentconfig.DiskMaintenanceModeDryRun}},
		{"disabled", set("polecat-default"), false, agentconfig.DiskMaintenanceModeDryRun,
			[]string{"polecat-default", "patrols.disk_maintenance is not active"}},
		{"unset", map[string]agentconfig.SandboxProfile{"polecat-default": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: "cache"}}, true, agentconfig.DiskMaintenanceModeDryRun, nil},
		{"applying", set("polecat-default"), true, agentconfig.DiskMaintenanceModeApply, nil},
		{"sorted", map[string]agentconfig.SandboxProfile{
			"zebra": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: "cache", CacheLibraries: libs},
			"alpha": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: "cache", CacheLibraries: libs},
		}, true, agentconfig.DiskMaintenanceModeDryRun, []string{"alpha, zebra"}},
		{"not a cache profile", map[string]agentconfig.SandboxProfile{
			"docker":   {Driver: agentconfig.SandboxDriverDocker, CacheLibraries: libs},
			"no claim": {Driver: agentconfig.SandboxDriverKubernetes, CacheLibraries: libs},
			"no libs":  {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: "cache"},
		}, true, agentconfig.DiskMaintenanceModeDryRun, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := librarySeedBlocked(tc.profiles, tc.active, tc.mode)
			if len(tc.want) == 0 && got != "" {
				t.Fatalf("librarySeedBlocked = %q, want empty", got)
			}
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("librarySeedBlocked = %q, want it to name %q", got, want)
				}
			}
		})
	}
}
