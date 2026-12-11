package daemon

import (
	"context"
	"maps"
	"slices"
	"strings"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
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

// librarySeedFreshCheck asks the registry what every claim's modules publish and
// makes the cache trim due when the claim is not known to carry that listing, so
// the seed runs within minutes of a publish. A listing that fails says the module
// once per gap and forces nothing; a claim two profiles seed differently is named
// and skipped.
func (d *Daemon) librarySeedFreshCheck(ctx context.Context, profiles map[string]agentconfig.SandboxProfile) {
	claims, skipped := librarySeedFreshClaims(profiles)
	for _, claim := range skipped {
		d.logger.Printf("disk_maintenance: library seed fresh: the cache claim %s is seeded differently by two profiles; skipped", claim)
	}
	s := d.diskMaintenanceSeams()
	for _, claim := range claims {
		published := make(map[string][]string, len(claim.Modules))
		for _, module := range claim.Modules {
			versions, err := s.libraryVersions(ctx, claim.Proxy, module)
			if err != nil {
				if d.diskMaintSchedule.allowLog("library seed fresh: "+module, s.now(), cacheTrimEarlyMinGap) {
					d.logger.Printf("disk_maintenance: library seed fresh: the cache claim %s: listing the module %s failed: %v", claim.Claim, module, err)
				}
				published = nil
				break
			}
			published[module] = versions
		}
		if published == nil {
			continue
		}
		knownKey, known := d.libraryKnownKey()
		if !librarySeedFreshDue(knownKey, known, cachevol.VersionsKey(published)) {
			continue
		}
		versions := 0
		for _, listed := range published {
			versions += len(listed)
		}
		d.logger.Printf("disk_maintenance: library seed fresh: the cache claim %s: modules %s publish %d version(s) the seed has not applied", claim.Claim, strings.Join(claim.Modules, ", "), versions)
		d.diskMaintSchedule.forceCacheTrimDue()
	}
}

// forceCacheTrimDue clears the cache trim's last run, so it reads as never run.
func (s *diskMaintSchedule) forceCacheTrimDue() {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.lastRun, diskMaintCacheTrimName)
}
