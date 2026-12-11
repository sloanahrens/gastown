package daemon

import (
	"reflect"
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
)

// TestLibrarySeedFreshClaims pins one entry per seeded claim in name order; a claim seeded with different libraries is skipped once.
func TestLibrarySeedFreshClaims(t *testing.T) {
	t.Parallel()
	devops := &agentconfig.SandboxCacheLibraries{Proxy: "http://p", Modules: []string{"gt.local/devops"}}
	other := &agentconfig.SandboxCacheLibraries{Proxy: "http://p", Modules: []string{"gt.local/other"}}
	k8s := func(claim string, libs *agentconfig.SandboxCacheLibraries) agentconfig.SandboxProfile {
		return agentconfig.SandboxProfile{Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: claim, CacheLibraries: libs}
	}
	a := librarySeedFreshClaim{"cache-a", "http://p", devops.Modules}
	b := librarySeedFreshClaim{"cache-b", "http://p", devops.Modules}
	for _, tc := range []struct {
		name     string
		profiles map[string]agentconfig.SandboxProfile
		want     []librarySeedFreshClaim
		skipped  []string
	}{
		{"one claim", map[string]agentconfig.SandboxProfile{"a": k8s("cache-a", devops)}, []librarySeedFreshClaim{a}, nil},
		{"no cache_libraries adds nothing", map[string]agentconfig.SandboxProfile{"a": k8s("cache-a", nil)}, nil, nil},
		{"other driver adds nothing", map[string]agentconfig.SandboxProfile{"a": {Driver: agentconfig.SandboxDriverDocker, KubernetesCacheClaim: "cache-a", CacheLibraries: devops}}, nil, nil},
		{"same libraries give one entry", map[string]agentconfig.SandboxProfile{"a": k8s("cache-a", devops), "b": k8s("cache-a", devops)}, []librarySeedFreshClaim{a}, nil},
		{"different libraries are skipped", map[string]agentconfig.SandboxProfile{"a": k8s("cache-a", devops), "b": k8s("cache-a", other)}, nil, []string{"cache-a"}},
		{"two claims sorted by name", map[string]agentconfig.SandboxProfile{"b": k8s("cache-b", devops), "a": k8s("cache-a", devops)}, []librarySeedFreshClaim{a, b}, nil},
	} {
		claims, skipped := librarySeedFreshClaims(tc.profiles)
		if !reflect.DeepEqual(claims, tc.want) || !reflect.DeepEqual(skipped, tc.skipped) {
			t.Fatalf("%s: librarySeedFreshClaims() = %+v, skipped %v; want %+v, skipped %v", tc.name, claims, skipped, tc.want, tc.skipped)
		}
	}
}

// TestLibrarySeedFreshDue pins that an unset or differing known key, and an empty wantKey, are due.
func TestLibrarySeedFreshDue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, knownKey string
		known          bool
		wantKey        string
		wantDue        bool
	}{
		{"known and equal", "v1", true, "v1", false},
		{"known and different", "v1", true, "v2", true},
		{"unset", "", false, "v1", true},
		{"empty wantKey", "v1", true, "", true},
	} {
		if got := librarySeedFreshDue(tc.knownKey, tc.known, tc.wantKey); got != tc.wantDue {
			t.Fatalf("%s: librarySeedFreshDue(%q, %v, %q) = %v, want %v", tc.name, tc.knownKey, tc.known, tc.wantKey, got, tc.wantDue)
		}
	}
}

// TestForceCacheTrimDue pins that forcing the cache trim makes it due inside the interval after a run.
func TestForceCacheTrimDue(t *testing.T) {
	t.Parallel()
	var s diskMaintSchedule
	now := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	s.record(diskMaintCacheTrimName, now)
	if s.cacheTrimDue(now.Add(time.Minute), time.Hour) {
		t.Fatal("cacheTrimDue inside the interval after a recorded run = true, want false")
	}
	s.forceCacheTrimDue()
	if !s.cacheTrimDue(now.Add(time.Minute), time.Hour) {
		t.Fatal("cacheTrimDue after forceCacheTrimDue = false, want true")
	}
}
