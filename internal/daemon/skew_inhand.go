package daemon

import (
	"context"
	"fmt"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/daemonimage"
)

// skewPinned reads the pins file on main and returns the commit it pins for
// tool (hm or om). A checkout or file that cannot be read, a file that does not
// parse, and a tool the file does not name are errors with an empty commit.
func (d *Daemon) skewPinned(ctx context.Context, tool string) (string, error) {
	data, err := d.readImagePinsFile(ctx)
	if err != nil {
		return "", fmt.Errorf("skew pinned %s: %w", tool, err)
	}
	ownerOf := func() (string, error) { return config.ResolveForgeOwner(d.config.TownRoot) }
	pins, err := parseImagePins(data, ownerOf)
	if err != nil {
		return "", fmt.Errorf("skew pinned %s: %s: %w", tool, daemonimage.PinsPath, err)
	}
	for _, pin := range pins {
		if pin.Name == tool {
			return pin.Commit, nil
		}
	}
	return "", fmt.Errorf("skew pinned %s: %s does not name that tool", tool, daemonimage.PinsPath)
}
