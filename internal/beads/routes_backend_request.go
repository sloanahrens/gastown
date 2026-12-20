package beads

import (
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"time"
)

// RouteBackendDeps are the seams RunRouteBackend uses: town lookup, clock, route writer and output.
type RouteBackendDeps struct {
	FindTown func() (string, error)
	Now      func() time.Time
	Set      func(beadsDir, prefix, backend, stamp string) (RouteBackendChange, error)
	Out      io.Writer
}

var routeBackendLabelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// RunRouteBackend validates label, stamps the request and sets one route's backend through deps.Set.
func RunRouteBackend(deps RouteBackendDeps, prefix, backend, label string) error {
	if !routeBackendLabelRe.MatchString(label) {
		return fmt.Errorf("invalid --label %q: must match %s because it names the backup %s",
			label, routeBackendLabelRe, RoutesFileName+".bak-<timestamp>-<label>")
	}
	town, err := deps.FindTown()
	if err != nil {
		return fmt.Errorf("route backend: %w", err)
	}
	stamp := deps.Now().UTC().Format("20060102T150405.000000000Z") + "-" + label
	c, err := deps.Set(filepath.Join(town, ".beads"), prefix, backend, stamp)
	if err != nil {
		if c.Backup != "" {
			fmt.Fprintf(deps.Out, "backup %s\n", c.Backup)
		}
		return fmt.Errorf("route backend: %w", err)
	}
	fmt.Fprintf(deps.Out, "route %s: backend %s -> %s; backup %s\n", c.Prefix, c.Was, c.Now, c.Backup)
	return nil
}
