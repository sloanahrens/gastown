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
	listA := &agentconfig.SandboxCacheLibraries{Proxy: "http://p", ListProxy: "http://list-a", Modules: devops.Modules}
	listB := &agentconfig.SandboxCacheLibraries{Proxy: "http://p", ListProxy: "http://list-b", Modules: devops.Modules}
	a := librarySeedFreshClaim{"cache-a", "http://p", "http://p", devops.Modules}
	b := librarySeedFreshClaim{"cache-b", "http://p", "http://p", devops.Modules}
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
		{"different list proxies are skipped", map[string]agentconfig.SandboxProfile{"a": k8s("cache-a", listA), "b": k8s("cache-a", listB)}, nil, []string{"cache-a"}},
		{"two claims sorted by name", map[string]agentconfig.SandboxProfile{"b": k8s("cache-b", devops), "a": k8s("cache-a", devops)}, []librarySeedFreshClaim{a, b}, nil},
	} {
		claims, skipped := librarySeedFreshClaims(tc.profiles)
		if !reflect.DeepEqual(claims, tc.want) || !reflect.DeepEqual(skipped, tc.skipped) {
			t.Fatalf("%s: librarySeedFreshClaims() = %+v, skipped %v; want %+v, skipped %v", tc.name, claims, skipped, tc.want, tc.skipped)
		}
	}
}

// TestLibrarySeedFreshCheck drives one row per outcome: an equal known key leaves
// the trim not due and silent; another key or none makes it due and, across
// repeated checks in the gap, logs once; a failed listing forces nothing and is
// said once in the gap, whichever module fails; a claim two profiles seed
// differently is named and skipped without a listing. A listing the seed already
// attempted forces nothing; a different attempted key still forces it.
func TestLibrarySeedFreshCheck(t *testing.T) {
	t.Parallel()
	const (
		module = "gt.local/devops"
		first  = "gt.local/a"
	)
	one := func(context.Context, string, string) ([]string, error) { return []string{"v1.0.0"}, nil }
	failOn := func(bad string) func(context.Context, string, string) ([]string, error) {
		return func(_ context.Context, _, m string) ([]string, error) {
			if m == bad {
				return nil, errors.New("the proxy is down")
			}
			return []string{"v1.0.0"}, nil
		}
	}
	key := cachevol.VersionsKey(map[string][]string{module: {"v1.0.0"}})
	other := cachevol.VersionsKey(map[string][]string{module: {"v2.0.0"}})
	profiles := librarySeedProfiles("http://forgejo:3000/go", module)
	twoModules := librarySeedProfiles("http://forgejo:3000/go", first, module)
	dueLog := "the cache claim " + cacheTrimClaimName + ": modules " + module + " publish 1 version(s) the seed has not applied"
	notKnownLog := "the cache claim " + cacheTrimClaimName + ": the seed's key is not known yet since the daemon started"
	skippedLog := "the cache claim " + cacheTrimClaimName + " is seeded differently by two profiles; skipped"
	differing := map[string]agentconfig.SandboxProfile{
		"a": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: cacheTrimClaimName, CacheLibraries: &agentconfig.SandboxCacheLibraries{Proxy: "http://a/go", Modules: []string{first}}},
		"b": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: cacheTrimClaimName, CacheLibraries: &agentconfig.SandboxCacheLibraries{Proxy: "http://b/go", Modules: []string{"gt.local/b"}}},
	}
	for _, tc := range []struct {
		name     string
		profiles map[string]agentconfig.SandboxProfile
		known    *string
		attempt  *string
		list     func(context.Context, string, string) ([]string, error)
		calls    int
		due      bool
		wantLog  string
		countOf  string
		wantN    int
	}{
		{
			name:     "known key equal",
			profiles: profiles,
			known:    &key,
			list:     one,
			calls:    1,
			due:      false,
		},
		{
			// The same listing with no attempted key still forces the trim once.
			name:     "known key differs",
			profiles: profiles,
			known:    &other,
			list:     one,
			calls:    1,
			due:      true,
			wantLog:  dueLog,
			countOf:  cacheTrimClaimName,
			wantN:    1,
		},
		{
			// Right after a restart the key is unset: the line asks, it does not
			// claim versions are unapplied, and it is said once per gap.
			name:     "no known key",
			profiles: profiles,
			list:     one,
			calls:    2,
			due:      true,
			wantLog:  notKnownLog,
			countOf:  cacheTrimClaimName,
			wantN:    1,
		},
		{
			// The seed already attempted this listing: a failure, a parked claim
			// or a running Job forces nothing and says nothing.
			name: "attempted key equals the listing", profiles: profiles, known: &other,
			attempt: &key, list: one, calls: 1, due: false,
		},
		{
			// A version published after the attempt is a new key and forces once.
			name: "attempted key differs from the listing", profiles: profiles, known: &other,
			attempt: &other, list: one, calls: 1, due: true, wantLog: dueLog,
		},
		{
			// Two checks in the gap must say the due claim once while it stays due.
			name:     "a due claim is said once in the gap",
			profiles: profiles,
			known:    &other,
			list:     one,
			calls:    2,
			due:      true,
			wantLog:  dueLog,
			countOf:  cacheTrimClaimName,
			wantN:    1,
		},
		{
			name:     "the first module's listing fails",
			profiles: twoModules,
			list:     failOn(first),
			calls:    2,
			due:      false,
			countOf:  first,
			wantN:    1,
		},
		{
			name:     "a later module's listing fails",
			profiles: twoModules,
			list:     failOn(module),
			calls:    2,
			due:      false,
			countOf:  module,
			wantN:    1,
		},
		{
			name:     "two profiles seed differently",
			profiles: differing,
			calls:    1,
			due:      false,
			wantLog:  skippedLog,
			countOf:  cacheTrimClaimName,
			wantN:    1,
		},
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
			if tc.attempt != nil {
				f.d.setLibraryAttemptedKey(*tc.attempt)
			}
			for call := 0; call < tc.calls; call++ {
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

// TestLibrarySeedFreshCheckListProxy pins the address a claim is listed at: the
// profile's list_proxy when it names one, else its proxy.
func TestLibrarySeedFreshCheckListProxy(t *testing.T) {
	t.Parallel()
	const module = "gt.local/devops"
	for _, tc := range []struct {
		name string
		libs *agentconfig.SandboxCacheLibraries
		want string
	}{
		{"list_proxy", &agentconfig.SandboxCacheLibraries{Proxy: "http://in-cluster.invalid/go", ListProxy: "http://reachable.example/go", Modules: []string{module}}, "http://reachable.example/go"},
		{"no list_proxy", &agentconfig.SandboxCacheLibraries{Proxy: "http://reachable.example/go", Modules: []string{module}}, "http://reachable.example/go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", nil)
			profiles := map[string]agentconfig.SandboxProfile{"a": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: cacheTrimClaimName, CacheLibraries: tc.libs}}
			var listed []string
			f.d.diskMaint.libraryVersions = func(_ context.Context, proxy, _ string) ([]string, error) {
				listed = append(listed, proxy)
				return []string{"v1.0.0"}, nil
			}
			f.d.librarySeedFreshCheck(t.Context(), profiles)
			if !reflect.DeepEqual(listed, []string{tc.want}) {
				t.Fatalf("libraryVersions listed through %v; want [%s]", listed, tc.want)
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
