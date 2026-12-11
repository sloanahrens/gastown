package daemon

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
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

// TestLibrarySeedFreshCheck drives one row per outcome: an equal known key leaves
// the trim not due and silent; another key or none makes it due with one line; a
// failed listing forces nothing and is said once in the gap; a claim two profiles
// seed differently is named and skipped without a listing.
func TestLibrarySeedFreshCheck(t *testing.T) {
	t.Parallel()
	const module = "gt.local/devops"
	one := func(context.Context, string, string) ([]string, error) { return []string{"v1.0.0"}, nil }
	key := cachevol.VersionsKey(map[string][]string{module: {"v1.0.0"}})
	other := cachevol.VersionsKey(map[string][]string{module: {"v2.0.0"}})
	profiles := librarySeedProfiles("http://forgejo:3000/go", module)
	dueLog := "the cache claim " + cacheTrimClaimName + ": modules " + module + " publish 1 version(s) the seed has not applied"
	skippedLog := "the cache claim " + cacheTrimClaimName + " is seeded differently by two profiles; skipped"
	fail := func(_ context.Context, _, m string) ([]string, error) {
		if m == module {
			return nil, errors.New("the proxy is down")
		}
		return []string{"v1.0.0"}, nil
	}
	differing := map[string]agentconfig.SandboxProfile{
		"a": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: cacheTrimClaimName, CacheLibraries: &agentconfig.SandboxCacheLibraries{Proxy: "http://a/go", Modules: []string{"gt.local/a"}}},
		"b": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: cacheTrimClaimName, CacheLibraries: &agentconfig.SandboxCacheLibraries{Proxy: "http://b/go", Modules: []string{"gt.local/b"}}},
	}
	for _, tc := range []struct {
		name             string
		profiles         map[string]agentconfig.SandboxProfile
		known            *string
		list             func(context.Context, string, string) ([]string, error)
		calls            int
		due              bool
		wantLog, countOf string
		wantN            int
	}{
		{"known key equal", profiles, &key, one, 1, false, "", "", 0},
		{"known key differs", profiles, &other, one, 1, true, dueLog, cacheTrimClaimName, 1},
		{"no known key", profiles, nil, one, 1, true, dueLog, cacheTrimClaimName, 1},
		{"a listing fails for one module", librarySeedProfiles("http://forgejo:3000/go", "gt.local/a", module), nil, fail, 2, false, "", module, 1},
		{"two profiles seed differently", differing, nil, nil, 1, false, skippedLog, cacheTrimClaimName, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", nil)
			f.setProfiles(tc.profiles)
			f.d.diskMaint.libraryVersions = tc.list
			if tc.list == nil { // a claim skipped before its listing must never reach the registry
				f.d.diskMaint.libraryVersions = func(context.Context, string, string) ([]string, error) {
					t.Fatal("listing ran for a claim two profiles seed differently")
					return nil, nil
				}
			}
			f.d.diskMaintSchedule.record(diskMaintCacheTrimName, diskMaintNow)
			if tc.known != nil {
				f.d.setLibraryKnownKey(*tc.known)
			}
			for range tc.calls {
				f.d.librarySeedFreshCheck(t.Context(), tc.profiles)
			}
			if got := f.d.diskMaintSchedule.cacheTrimDue(diskMaintNow.Add(time.Minute), time.Hour); got != tc.due {
				t.Errorf("cacheTrimDue = %v; want %v", got, tc.due)
			}
			if tc.wantLog == "" && tc.countOf == "" && f.log.Len() != 0 {
				t.Errorf("the log %q is not empty", f.log.String())
			}
			if !strings.Contains(f.log.String(), tc.wantLog) {
				t.Errorf("the log %q does not say %q", f.log.String(), tc.wantLog)
			}
			if tc.countOf != "" && strings.Count(f.log.String(), tc.countOf) != tc.wantN {
				t.Errorf("the log %q names %q %d time(s); want %d", f.log.String(), tc.countOf, strings.Count(f.log.String(), tc.countOf), tc.wantN)
			}
		})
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
