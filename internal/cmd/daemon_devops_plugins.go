package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/notify"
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

// syncDevopsPluginsAtStart syncs the image's devops plugins into the town at
// start and logs one line: an absent source logs its path, and otherwise the
// line names what was installed and how many were already up to date. A failed
// sync is logged and raised like a failed plugin, and the start goes on
// (gt-87vt87).
func syncDevopsPluginsAtStart(sourceDir, townRoot string, logf func(string, ...any), raise func(townRoot, message string) error) {
	if _, err := os.Stat(sourceDir); errors.Is(err, os.ErrNotExist) {
		logf("devops plugins not installed: image source directory %s is absent", sourceDir)
		return
	}
	result, err := installDevopsPlugins(sourceDir, townRoot)
	var failed []string
	switch {
	case err != nil:
		failed = []string{err.Error()}
	case result != nil && len(result.Errors) > 0:
		failed = result.Errors
	}
	if len(failed) > 0 {
		message := strings.Join(failed, "; ")
		line := "devops plugins install failed: " + oneLine(message)
		if raiseErr := raise(townRoot, message); raiseErr != nil {
			line += "; raising the failure did not land: " + oneLine(raiseErr.Error())
		}
		logf("%s", line)
		return
	}
	logf("devops plugins: %d installed (%s); %d already up to date",
		len(result.Copied), strings.Join(result.Copied, ", "), len(result.Skipped))
}

// raiseDevopsPluginsFailure raises a failed sync as the daemon raises a failed
// plugin: a HIGH escalation under plugin:devops-plugins:failed, sent as the
// daemon. raise is notify.Raise in production and a recorder in tests.
func raiseDevopsPluginsFailure(townRoot, message string, raise func(notify.EscalationRequest, *config.EscalationConfig) (*notify.RaiseResult, error)) error {
	cfg, err := config.LoadOrCreateEscalationConfig(config.EscalationConfigPath(townRoot))
	if err != nil {
		return fmt.Errorf("load the escalation config: %w", err)
	}
	_, err = raise(notify.EscalationRequest{
		TownRoot:    townRoot,
		Severity:    config.SeverityHigh,
		Description: "devops plugins install failed: " + oneLine(message),
		Reason:      message,
		Source:      "plugin:devops-plugins",
		Fingerprint: "plugin:devops-plugins:failed",
		EscalatedBy: "daemon",
	}, cfg)
	return err
}
