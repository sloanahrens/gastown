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
	Claim, Proxy, ListProxy string
	Modules                 []string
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
			seeded[c] = librarySeedFreshClaim{c, libs.Proxy, libs.ListingProxy(), slices.Clone(libs.Modules)}
		} else if got.Proxy != libs.Proxy || got.ListProxy != libs.ListingProxy() || !slices.Equal(got.Modules, libs.Modules) {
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

// librarySeedFreshCheck lists the versions every claim's modules publish and
// makes the cache trim due unless the claim is known to carry that listing, so a
// publish is seeded within minutes. It logs a due claim once per gap and keeps
// the trim forced on every check; when the known key is unset it says the key is
// not known yet since the daemon started instead of calling the versions
// unapplied. A listing that fails is logged once per gap for that module and
// forces nothing; a claim two profiles seed differently is logged once and
// skipped. A listing whose key the seed already attempted forces nothing, so a
// failure, a parked claim or a running Job is not retried; a newly published
// version is a new key and is attempted once.
func (d *Daemon) librarySeedFreshCheck(ctx context.Context, profiles map[string]agentconfig.SandboxProfile) {
	claims, skipped := librarySeedFreshClaims(profiles)
	for _, claim := range skipped {
		d.logger.Printf("disk_maintenance: library seed fresh: the cache claim %s is seeded differently by two profiles; skipped", claim)
	}
	s := d.diskMaintenanceSeams()
	for _, claim := range claims {
		published := make(map[string][]string, len(claim.Modules))
		for _, module := range claim.Modules {
			versions, err := s.libraryVersions(ctx, claim.ListProxy, module)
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
		wantKey := cachevol.VersionsKey(published)
		if !librarySeedFreshDue(knownKey, known, wantKey) {
			continue
		}
		// The seed already tried this listing, whatever the outcome, so forcing
		// the trim again would retry a failure, a parked claim or a running Job.
		if attempted, ok := d.libraryAttemptedKey(); ok && attempted == wantKey {
			continue
		}
		versions := 0
		for _, listed := range published {
			versions += len(listed)
		}
		// The claim stays due until the seed records its key, so the trim is
		// forced on every check; only the line is said once per gap, since a
		// trim slower than the tick would otherwise log on each pass.
		if d.diskMaintSchedule.allowLog("library seed fresh due: "+claim.Claim, s.now(), cacheTrimEarlyMinGap) {
			if !known {
				d.logger.Printf("disk_maintenance: library seed fresh: the cache claim %s: the seed's key is not known yet since the daemon started; the trim is being checked", claim.Claim)
			} else {
				d.logger.Printf("disk_maintenance: library seed fresh: the cache claim %s: modules %s publish %d version(s) the seed has not applied", claim.Claim, strings.Join(claim.Modules, ", "), versions)
			}
		}
		d.diskMaintSchedule.forceCacheTrimDue()
	}
}

// forceCacheTrimDue clears the cache trim's last run, so it reads as never run.
func (s *diskMaintSchedule) forceCacheTrimDue() {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.lastRun, diskMaintCacheTrimName)
}
