package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/plugin"
)

// installDevopsPlugins copies the image's devops plugins from sourceDir into
// the town at <townRoot>/devops/plugins. Force replaces the town's old
// hand-made copies the sync would otherwise protect, and Clean stays off so a
// plugin only the town carries is left in place. A host daemon has no image
// source, so an absent source is not an error and returns an empty result
// (gt-xdlwry).
func installDevopsPlugins(sourceDir, townRoot string) (*plugin.SyncResult, error) {
	if _, err := os.Stat(sourceDir); errors.Is(err, os.ErrNotExist) {
		return &plugin.SyncResult{}, nil
	} else if err != nil {
		return nil, fmt.Errorf("read the image's devops plugins %s: %w", sourceDir, err)
	}
	targetDir := filepath.Join(townRoot, "devops", "plugins")
	result, err := plugin.SyncPluginsWithOptions(sourceDir, targetDir, plugin.SyncOptions{Force: true})
	if err != nil {
		return nil, fmt.Errorf("sync the image's devops plugins to %s: %w", targetDir, err)
	}
	return result, nil
}
