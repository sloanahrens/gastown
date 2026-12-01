package daemon

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"

	"github.com/steveyegge/gastown/internal/config"
)

// rigPostLandIntegrationStatusContextErr reads merge_queue.post_land_integration_status_context
// from the rig's own settings only: a missing file is no setting and no error.
func rigPostLandIntegrationStatusContextErr(rigPath string) (string, error) {
	settings, err := config.LoadRigSettings(config.RigSettingsPath(rigPath))
	if errors.Is(err, config.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if settings == nil || settings.MergeQueue == nil {
		return "", nil
	}
	return strings.TrimSpace(settings.MergeQueue.PostLandIntegrationStatusContext), nil
}

// postLandIntegrationStatusContextFunc reads that setting for a runner, returning
// "" on an error and logging each distinct error once.
func postLandIntegrationStatusContextFunc(rigName, rigPath string, logf func(string, ...any)) func() string {
	var mu sync.Mutex
	logged := map[string]bool{}
	return func() string {
		name, err := rigPostLandIntegrationStatusContextErr(rigPath)
		if err != nil {
			mu.Lock()
			first := !logged[err.Error()]
			logged[err.Error()] = true
			mu.Unlock()
			if first {
				logf("post-land integration: %s: check off, settings unreadable: %v", rigName, err)
			}
			return ""
		}
		return name
	}
}

// PostLandIntegrationStatePath is a rig's pending integration verdicts, beside
// RedMainStatePath; "+" is outside plainRigName's pattern, so no rig's red-main
// file has this name.
func PostLandIntegrationStatePath(townRoot, rigName string) string {
	return filepath.Join(townRoot, ".runtime", "red-main", rigName+"+integration.json")
}
