package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

const (
	librarySeedStateVerb  = "get job " + cachevol.DefaultLibraryJobName + " -n " + cacheTrimNamespace + " -o json"
	librarySeedLogVerb    = "logs job/" + cachevol.DefaultLibraryJobName + " -n " + cacheTrimNamespace + " -c libs --tail=1"
	librarySeedDeleteVerb = "delete job " + cachevol.DefaultLibraryJobName + " -n " + cacheTrimNamespace + " --ignore-not-found --wait=true --timeout=60s"
	// librarySeedAbsent is kubectl's answer for a Job the cluster does not hold.
	librarySeedAbsent = `Error from server (NotFound): jobs.batch "` + cachevol.DefaultLibraryJobName + `" not found`
)

// librarySeedProfiles is one kubernetes profile mounting the fixture's claim and
// seeding it with the libraries named.
func librarySeedProfiles(proxy string, modules ...string) map[string]agentconfig.SandboxProfile {
	return map[string]agentconfig.SandboxProfile{
		"polecat-default": {
			Driver:               agentconfig.SandboxDriverKubernetes,
			KubernetesCacheClaim: cacheTrimClaimName,
			CacheLibraries:       &agentconfig.SandboxCacheLibraries{Proxy: proxy, Modules: modules},
		},
	}
}

// librarySeedListing makes f's version lister answer one published v1.0.0 per
// module, so a seed never reaches a proxy.
func librarySeedListing(f *cacheTrimFixture) {
	f.d.diskMaint.libraryVersions = func(context.Context, string, string) ([]string, error) {
		return []string{"v1.0.0"}, nil
	}
}

// newLibrarySeedFixture is the trim fixture with one profile that seeds the
// claim's libraries from a proxy, and a fake listing for it.
func newLibrarySeedFixture(t *testing.T, overrides map[string]cliReply) *cacheTrimFixture {
	t.Helper()
	f := newCacheTrimFixture(t, "", overrides)
	f.setProfiles(librarySeedProfiles("http://forgejo:3000/go", "gt.local/devops"))
	librarySeedListing(f)
	return f
}

// TestLibrarySeedClaim drives one row per job state and per error: an absent Job
// ends in one apply and a completed one in a delete and an apply, unless its
// annotation is the listing's key, which is current and does nothing; a failed
// one applies nothing and returns the parking error with its last log line; and a
// profile, listing, state-read, build, delete and apply error each name the claim.
// Each row also pins its decision line, or that a failed delete or apply logs none.
func TestLibrarySeedClaim(t *testing.T) {
	t.Parallel()
	complete := `{"status":{"conditions":[{"type":"Complete","status":"True"}]}}`
	failed := `{"status":{"conditions":[{"type":"Failed","status":"True"}]}}`
	key := cachevol.VersionsKey(map[string][]string{"gt.local/devops": {"v1.0.0"}})
	annotated := func(k string) string {
		return `{"metadata":{"annotations":{"` + cachevol.LibraryVersionsAnnotation + `":"` + k + `"}},"status":{"conditions":[{"type":"Complete","status":"True"}]}}`
	}
	for _, tc := range []struct {
		name            string
		setup           func(*cacheTrimFixture)
		overrides       map[string]cliReply
		image           string
		applyCalls      int
		deleteCalls     int
		wantErr, parked bool
		has             string
		wantLog         string
		notLog          string
		wantKey         string
		wantAppliedKey  string
		wantAttempted   bool
	}{
		{"absent", nil, map[string]cliReply{librarySeedStateVerb: {stderr: librarySeedAbsent, code: 1}}, "gastown-polecat:dev", 1, 0, false, false, "", "the library seed of " + cacheTrimClaimName + ": modules gt.local/devops, 1 version(s): applied the library Job", "", key, key, true},
		{"complete", nil, map[string]cliReply{librarySeedStateVerb: {stdout: complete}}, "gastown-polecat:dev", 1, 1, false, false, "", "version(s): re-applied the library Job", "", key, key, true},
		{"complete, current", nil, map[string]cliReply{librarySeedStateVerb: {stdout: annotated(key)}}, "gastown-polecat:dev", 0, 0, false, false, "", "version(s): the library Job is current", "", key, "", true},
		{"complete, another key", nil, map[string]cliReply{librarySeedStateVerb: {stdout: annotated(strings.Repeat("ab", 32))}}, "gastown-polecat:dev", 1, 1, false, false, "", "version(s): re-applied the library Job", "", key, key, true},
		{"active", nil, map[string]cliReply{librarySeedStateVerb: {stdout: `{"status":{"active":1}}`}}, "gastown-polecat:dev", 0, 0, false, false, "", "version(s): the library Job is still running", "", "", "", true},
		{"failed", nil, map[string]cliReply{librarySeedStateVerb: {stdout: failed}, librarySeedLogVerb: {stdout: "seed-libs: the proxy refused\n"}}, "gastown-polecat:dev", 0, 0, true, true, "seed-libs: the proxy refused", "version(s): the library Job is failed, so the claim stays parked", "", "", "", true},
		{"failed without a log line", nil, map[string]cliReply{librarySeedStateVerb: {stdout: failed}}, "gastown-polecat:dev", 0, 0, true, true, "its logs hold no line", "version(s): the library Job is failed", "", "", "", true},
		{"the profiles cannot be read", func(f *cacheTrimFixture) {
			f.d.diskMaint.sandboxes = func() (map[string]agentconfig.SandboxProfile, error) {
				return nil, errors.New("the settings cannot be read")
			}
		}, nil, "gastown-polecat:dev", 0, 0, true, false, "", "", "", "", "", false},
		{"no profile seeds the claim", func(f *cacheTrimFixture) {
			f.setProfiles(map[string]agentconfig.SandboxProfile{
				"polecat-default": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: cacheTrimClaimName},
			})
		}, nil, "gastown-polecat:dev", 0, 0, true, false, "", "", "", "", "", false},
		{"two profiles seed different libraries", func(f *cacheTrimFixture) {
			f.setProfiles(map[string]agentconfig.SandboxProfile{
				"a": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: cacheTrimClaimName,
					CacheLibraries: &agentconfig.SandboxCacheLibraries{Proxy: "http://a/go", Modules: []string{"gt.local/a"}}},
				"b": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: cacheTrimClaimName,
					CacheLibraries: &agentconfig.SandboxCacheLibraries{Proxy: "http://b/go", Modules: []string{"gt.local/b"}}},
			})
		}, nil, "gastown-polecat:dev", 0, 0, true, false, "", "", "", "", "", false},
		{"two profiles differ on the list address", func(f *cacheTrimFixture) {
			f.setProfiles(map[string]agentconfig.SandboxProfile{
				"a": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: cacheTrimClaimName, CacheLibraries: &agentconfig.SandboxCacheLibraries{Proxy: "http://same/go", ListProxy: "http://a-list/go", Modules: []string{"gt.local/a"}}},
				"b": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: cacheTrimClaimName, CacheLibraries: &agentconfig.SandboxCacheLibraries{Proxy: "http://same/go", ListProxy: "http://b-list/go", Modules: []string{"gt.local/a"}}},
			})
		}, nil, "gastown-polecat:dev", 0, 0, true, false, "different libraries", "", "", "", "", false},
		{"a listing fails for one module", func(f *cacheTrimFixture) {
			f.setProfiles(librarySeedProfiles("http://forgejo:3000/go", "gt.local/a", "gt.local/devops"))
			f.d.diskMaint.libraryVersions = func(_ context.Context, _, module string) ([]string, error) {
				if module == "gt.local/devops" {
					return nil, errors.New("the proxy is down")
				}
				return []string{"v1.0.0"}, nil
			}
		}, nil, "gastown-polecat:dev", 0, 0, true, false, "gt.local/devops", "", "", "", "", false},
		{"the state read fails", nil, map[string]cliReply{librarySeedStateVerb: {stderr: "Error from server: forbidden", code: 1}}, "gastown-polecat:dev", 0, 0, true, false, "", "", "", "", "", true},
		{"the build refuses", nil, map[string]cliReply{librarySeedStateVerb: {stderr: librarySeedAbsent, code: 1}}, "", 0, 0, true, false, "", "", "version(s):", "", "", true},
		{"the delete fails", nil, map[string]cliReply{librarySeedStateVerb: {stdout: complete}, librarySeedDeleteVerb: {stderr: "Error from server: forbidden", code: 1}}, "gastown-polecat:dev", 0, 1, true, false, "", "", "version(s):", "", "", true},
		{"the apply fails", func(f *cacheTrimFixture) { f.d.setLibraryKnownKey("a previous key") }, map[string]cliReply{librarySeedStateVerb: {stderr: librarySeedAbsent, code: 1}, cacheTrimApplyVerb: {stderr: "Error from server: forbidden", code: 1}}, "gastown-polecat:dev", 1, 0, true, false, "", "", "version(s):", "a previous key", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLibrarySeedFixture(t, tc.overrides)
			if tc.setup != nil {
				tc.setup(f)
			}
			err := f.d.librarySeedClaim(context.Background(), "/kubeconfig", cacheTrimClaim{ClaimName: cacheTrimClaimName}, tc.image, cacheTrimNamespace)
			if (err != nil) != tc.wantErr {
				t.Fatalf("librarySeedClaim = %v; want an error %v", err, tc.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), cacheTrimClaimName) {
				t.Errorf("the error %q does not name the claim %s", err, cacheTrimClaimName)
			}
			if errors.Is(err, errLibrarySeedParked) != tc.parked {
				t.Errorf("errors.Is(err, errLibrarySeedParked) = %v; want %v", errors.Is(err, errLibrarySeedParked), tc.parked)
			}
			if tc.has != "" && !strings.Contains(err.Error(), tc.has) {
				t.Errorf("the error %q does not carry %q", err, tc.has)
			}
			if got := len(f.applyCalls()); got != tc.applyCalls {
				t.Errorf("the seed made %d apply call(s); want %d", got, tc.applyCalls)
			}
			if _, deleted := f.indexOf(librarySeedDeleteVerb); deleted != (tc.deleteCalls > 0) {
				t.Errorf("the seed deleted the Job: %v; want %v", deleted, tc.deleteCalls > 0)
			}
			if tc.wantLog != "" && !strings.Contains(f.log.String(), tc.wantLog) {
				t.Errorf("the log %q does not say %q", f.log.String(), tc.wantLog)
			}
			if tc.notLog != "" && strings.Contains(f.log.String(), tc.notLog) {
				t.Errorf("the log %q says %q, but the work it names did not finish", f.log.String(), tc.notLog)
			}
			if got, ok := f.d.libraryKnownKey(); tc.wantKey != "" && (!ok || got != tc.wantKey) {
				t.Errorf("the known key = (%q, %v); want (%q, true)", got, ok, tc.wantKey)
			}
			if got, ok := f.d.libraryAttemptedKey(); ok != tc.wantAttempted || (tc.wantAttempted && got != key) {
				t.Errorf("the attempted key = (%q, %v); want the listing key recorded = %v", got, ok, tc.wantAttempted)
			}
			if tc.wantAppliedKey != "" {
				if got := f.appliedTrimJob(t).Metadata.Annotations[cachevol.LibraryVersionsAnnotation]; got != tc.wantAppliedKey {
					t.Errorf("the applied Job annotation = %q; want %q", got, tc.wantAppliedKey)
				}
			}
		})
	}
}

// TestLibraryAttemptedKey pins that an unset key reads apart from a set empty
// one: the bool reports whether it was set, not its content.
func TestLibraryAttemptedKey(t *testing.T) {
	t.Parallel()

	d := &Daemon{}
	if key, ok := d.libraryAttemptedKey(); ok || key != "" {
		t.Fatalf("new daemon libraryAttemptedKey() = (%q, %v), want (\"\", false)", key, ok)
	}
	d.setLibraryAttemptedKey("k")
	if key, ok := d.libraryAttemptedKey(); !ok || key != "k" {
		t.Fatalf("after setLibraryAttemptedKey(\"k\") libraryAttemptedKey() = (%q, %v), want (\"k\", true)", key, ok)
	}
}

// TestLibrarySeedJobKeepsProxy pins that the Job pulls from the proxy, not the list address (gt-f3mh9m).
func TestLibrarySeedJobKeepsProxy(t *testing.T) {
	t.Parallel()
	const proxy, listProxy = "http://in-cluster.invalid/go", "http://reachable.example/go"
	f := newLibrarySeedFixture(t, map[string]cliReply{librarySeedStateVerb: {stderr: librarySeedAbsent, code: 1}})
	profiles := librarySeedProfiles(proxy, "gt.local/devops")
	profiles["polecat-default"].CacheLibraries.ListProxy = listProxy
	f.setProfiles(profiles)
	if err := f.d.librarySeedClaim(context.Background(), "/kubeconfig", cacheTrimClaim{ClaimName: cacheTrimClaimName}, "gastown-polecat:dev", cacheTrimNamespace); err != nil {
		t.Fatalf("librarySeedClaim = %v, want none", err)
	}
	args := f.appliedTrimJob(t).Spec.Template.Spec.Containers[0].Args
	if !slices.Contains(args, proxy) || slices.Contains(args, listProxy) {
		t.Fatalf("the applied Job's args = %q, want the proxy %q and not the list address %q", args, proxy, listProxy)
	}
}
