package beads

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/bdgateway"
	"github.com/steveyegge/gastown/internal/config"
)

// RouteBackendChange is what SetRouteBackend did: Backup is the old file's copy
// ("" when none), Changed is true when the new table was written.
type RouteBackendChange struct {
	Prefix, Was, Now, Backup string
	Changed                  bool
}

// SetRouteBackend sets or removes one route's backend in beadsDir's routes.jsonl.
func SetRouteBackend(beadsDir, prefix, backend, stamp string) (RouteBackendChange, error) {
	return setRouteBackend(beadsDir, prefix, backend, stamp, bdgateway.PushWorkspace)
}

// setRouteBackend stops at the first failing step, so a refused request leaves the file alone.
func setRouteBackend(beadsDir, prefix, backend, stamp string, push pushWorkspaceFunc) (RouteBackendChange, error) {
	c := RouteBackendChange{Prefix: prefix, Now: backend}
	if backend != BackendTracker && backend != BackendDolt {
		return c, fmt.Errorf("backend must be %q or %q, got %q", BackendTracker, BackendDolt, backend)
	}
	path := filepath.Join(beadsDir, RoutesFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		return c, fmt.Errorf("reading routes: %w", err)
	}
	routes, err := parseRoutesStrict(path, data)
	if err != nil {
		return c, err
	}
	idx, count := -1, 0
	for i, r := range routes {
		if r.Prefix == prefix {
			idx, count = i, count+1
		}
	}
	if count != 1 {
		return c, fmt.Errorf("%s names prefix %q on %d routes, want exactly one", path, prefix, count)
	}
	c.Was = routes[idx].BackendName()
	if c.Was == backend {
		return c, nil
	}
	if c.Backup, err = config.BackupFile(path, stamp); err != nil {
		return c, err
	}
	routes[idx].Backend = ""
	if backend == BackendTracker {
		routes[idx].Backend = BackendTracker
	}
	// writeRoutes reaches its push only after the rename, so a push means the file was written.
	err = writeRoutes(beadsDir, routes, func(ctx context.Context, root string) (string, error) {
		c.Changed = true
		return push(ctx, root)
	})
	if err != nil {
		return c, fmt.Errorf("%w; the old routes file is kept at %s", err, c.Backup)
	}
	return c, nil
}

// parseRoutesStrict reads each non-blank line as a route. A comment or malformed
// line is an error, not a skip: writeRoutes rewrites the file from these routes.
func parseRoutesStrict(path string, data []byte) ([]Route, error) {
	var routes []Route
	for i, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		var r Route
		if strings.HasPrefix(line, "#") || json.Unmarshal([]byte(line), &r) != nil || r.Prefix == "" || r.Path == "" {
			return nil, fmt.Errorf("%s line %d is not a route; rewriting the file would drop it", path, i+1)
		}
		routes = append(routes, r)
	}
	return routes, nil
}
