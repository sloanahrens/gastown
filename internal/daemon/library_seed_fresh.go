package daemon

import (
	"maps"
	"slices"

	agentconfig "github.com/steveyegge/gastown/internal/config"
)

// librarySeedFreshClaim is a cache claim the freshness tick asks the registry about.
type librarySeedFreshClaim struct {
	Claim, Proxy string
	Modules      []string
}

// librarySeedFreshClaims returns the claims a kubernetes profile mounts with
// cache_libraries, in claim-name order; a claim two profiles seed differently is skipped.
func librarySeedFreshClaims(profiles map[string]agentconfig.SandboxProfile) (claims []librarySeedFreshClaim, skipped []string) {
	seeded, refused := map[string]librarySeedFreshClaim{}, map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(profiles)) {
		p := profiles[name]
		c, libs := p.KubernetesCacheClaim, p.CacheLibraries
		if p.Driver != agentconfig.SandboxDriverKubernetes || c == "" || libs == nil || refused[c] {
			continue
		}
		got, ok := seeded[c]
		if !ok {
			seeded[c] = librarySeedFreshClaim{c, libs.Proxy, slices.Clone(libs.Modules)}
		} else if got.Proxy != libs.Proxy || !slices.Equal(got.Modules, libs.Modules) {
			refused[c] = true
			delete(seeded, c)
		}
	}
	for _, c := range slices.Sorted(maps.Keys(seeded)) {
		claims = append(claims, seeded[c])
	}
	return claims, slices.Sorted(maps.Keys(refused))
}

// librarySeedFreshDue reports whether the trim pass is due: an unset or differing
// known key, or an empty wantKey, is due.
func librarySeedFreshDue(knownKey string, known bool, wantKey string) bool {
	return !known || wantKey == "" || knownKey != wantKey
}

// forceCacheTrimDue clears the cache trim's last run, so it reads as never run.
func (s *diskMaintSchedule) forceCacheTrimDue() {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.lastRun, diskMaintCacheTrimName)
}
