package daemon

import (
	"context"
	"slices"
	"testing"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

// newLibrarySeedPassFixture seeds two claims: the first's Job state is forbidden,
// so its seed fails; the second's is absent, so its seed applies.
func newLibrarySeedPassFixture(t *testing.T) (*cacheTrimFixture, *notifyfake.Recorder, func()) {
	t.Helper()
	const otherClaim, otherNamespace, image = "other-claim", "sandbox-b", "gastown-polecat:dev"
	f := newCacheTrimFixture(t, agentconfig.DiskMaintenanceModeApply, map[string]cliReply{
		librarySeedStateVerb: {stderr: "Error from server: forbidden", code: 1},
		"get job " + cachevol.DefaultLibraryJobName + " -n " + otherNamespace + " -o json": {stderr: librarySeedAbsent, code: 1},
	})
	rec := notifyfake.New()
	f.d.notifier = rec
	libs := &agentconfig.SandboxCacheLibraries{Proxy: "http://forgejo:3000/go", Modules: []string{"gt.local/a"}}
	profiles := map[string]agentconfig.SandboxProfile{
		"a": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: cacheTrimClaimName, CacheLibraries: libs},
		"b": {Driver: agentconfig.SandboxDriverKubernetes, KubernetesCacheClaim: otherClaim, CacheLibraries: libs},
	}
	f.setProfiles(profiles)
	librarySeedListing(f)
	pass := func() {
		f.d.librarySeedPass(context.Background(), "/kubeconfig", profiles, cacheTrimClaim{ClaimName: cacheTrimClaimName, Image: image}, image, []string{cacheTrimNamespace}, true)
		f.d.librarySeedPass(context.Background(), "/kubeconfig", profiles, cacheTrimClaim{ClaimName: otherClaim, Image: image}, image, []string{otherNamespace}, true)
	}
	return f, rec, pass
}

// TestLibrarySeedPassFollowsCacheLibraries runs the trim pass in apply mode: a
// claim whose profile names cache_libraries is seeded, and one without is not.
func TestLibrarySeedPassFollowsCacheLibraries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		libs       *agentconfig.SandboxCacheLibraries
		wantSeeded bool
	}{
		{"configured", &agentconfig.SandboxCacheLibraries{Proxy: "http://forgejo:3000/go", Modules: []string{"gt.local/devops"}}, true},
		{"not configured", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, agentconfig.DiskMaintenanceModeApply, map[string]cliReply{
				librarySeedStateVerb: {stderr: librarySeedAbsent, code: 1},
			})
			f.setProfiles(map[string]agentconfig.SandboxProfile{"polecat-default": {Driver: agentconfig.SandboxDriverKubernetes,
				Image: "gastown-polecat:dev", KubernetesCacheClaim: cacheTrimClaimName, CacheLibraries: tc.libs}})
			librarySeedListing(f)
			f.d.runDiskMaintenance()
			if _, seeded := f.indexOf(librarySeedStateVerb); seeded != tc.wantSeeded {
				t.Errorf("the pass read the library Job state: %v; want %v", seeded, tc.wantSeeded)
			}
		})
	}
}

// TestLibrarySeedPassRaisesOneItem pins the "one fails" row: one item, and the next claim seeds.
func TestLibrarySeedPassRaisesOneItem(t *testing.T) {
	t.Parallel()
	f, rec, pass := newLibrarySeedPassFixture(t)
	pass()
	if n := len(rec.OpenEscalations(librarySeedAlertKey(cacheTrimNamespace, cacheTrimClaimName))); n != 1 {
		t.Errorf("open items for the failed claim = %d, want one", n)
	}
	if n := len(f.applyCalls()); n != 1 {
		t.Errorf("the pass applied %d Job(s), want one: the claim after the failed one", n)
	}
}

// TestLibrarySeedPassClearsOnNextSuccess pins the "cleared" row.
func TestLibrarySeedPassClearsOnNextSuccess(t *testing.T) {
	t.Parallel()
	f, rec, pass := newLibrarySeedPassFixture(t)
	key := librarySeedAlertKey(cacheTrimNamespace, cacheTrimClaimName)
	pass()
	f.setOverride(librarySeedStateVerb, cliReply{stderr: librarySeedAbsent, code: 1})
	pass()
	clears := rec.Clears()
	if n := len(rec.OpenEscalations(key)); n != 0 || len(clears) == 0 || !slices.Contains(clears[len(clears)-1].Fingerprints, key) {
		t.Errorf("the next success did not clear the item: open %d, clears %+v", n, clears)
	}
}
