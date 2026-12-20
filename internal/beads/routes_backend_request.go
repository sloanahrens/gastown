package beads

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"time"
)

// RouteBackendDeps are the seams RunRouteBackend uses: town lookup, clock, route writer, workspace pusher and output.
type RouteBackendDeps struct {
	FindTown func() (string, error)
	Now      func() time.Time
	Set      func(beadsDir, prefix, backend, stamp string) (RouteBackendChange, error)
	Push     func(ctx context.Context, townRoot string) (string, error)
	Out      io.Writer
}

var routeBackendLabelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// RunRouteBackend validates label, stamps the request, sets one route's backend through deps.Set and pushes the town workspace through deps.Push.
func RunRouteBackend(deps RouteBackendDeps, prefix, backend, label string) error {
	if !routeBackendLabelRe.MatchString(label) {
		return fmt.Errorf("invalid --label %q: must match %s because it names the backup %s",
			label, routeBackendLabelRe, RoutesFileName+".bak-<timestamp>-<label>")
	}
	if deps.Push == nil {
		return errors.New("route backend: no workspace pusher is wired")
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
	hash, err := deps.Push(context.Background(), town)
	if err == nil && hash == "" {
		err = errors.New("the push returned no manifest hash")
	}
	if err != nil {
		return fmt.Errorf("route backend: the route is written (backup %s) but the gateway workspace was not pushed: %w; run gt bd workspace push, or put the route back with this verb", c.Backup, err)
	}
	fmt.Fprintf(deps.Out, "workspace %s\n", hash)
	return nil
}
