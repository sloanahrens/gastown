package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

// librarySeedPublished returns what the registry publishes for every module of
// libs, listed in module order, with cachevol.VersionsKey of that listing. A
// claim that names no module is refused, and the first module the proxy fails to
// list returns an error naming the module and the list address's host, never the
// reply; a failure returns no listing, so a partial read never reads as a
// complete one (gt-ugcmpf, gt-f3mh9m).
func (d *Daemon) librarySeedPublished(ctx context.Context, libs *agentconfig.SandboxCacheLibraries) (map[string][]string, string, error) {
	if len(libs.Modules) == 0 {
		return nil, "", errors.New("the claim names no module, so the seed has nothing to list")
	}
	listing := libs.ListingProxy()
	host := listing
	if u, err := url.Parse(listing); err == nil && u.Host != "" {
		host = u.Host
	}
	list := d.diskMaintenanceSeams().libraryVersions
	published := make(map[string][]string, len(libs.Modules))
	for _, module := range libs.Modules {
		versions, err := list(ctx, listing, module)
		if err != nil {
			return nil, "", fmt.Errorf("listing the published versions of the module %q on the proxy %s: %w", module, host, err)
		}
		published[module] = versions
	}
	return published, cachevol.VersionsKey(published), nil
}
