package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// seatPresubmitCommand returns merge_queue.seat_presubmit_command from the
// seat's own rig settings file, or "" when cwd is not inside a file-mode seat
// or its sandbox town holds no rig with that file. It deliberately leaves out
// the rig-root and repo-committed tiers: a repo-committed key must not turn the
// check on for every seat (gt-swg32t). A file that cannot be read or decoded is
// an error naming it.
func seatPresubmitCommand(cwd string) (string, error) {
	root, err := taskfile.FindSeatRoot(cwd)
	if err != nil || root == "" {
		return "", err
	}
	settings, err := seatRigSettings(filepath.Join(root, taskfile.SeatTownDir))
	if err != nil || settings == nil || settings.MergeQueue == nil {
		return "", err
	}
	return settings.MergeQueue.SeatPresubmitCommand, nil
}

// seatRigSettings is the settings file of the seat's own rig: the first rig
// directory, in name order, under its sandbox town whose settings/config.json
// loads. It is nil when no rig directory has one.
func seatRigSettings(townRoot string) (*config.RigSettings, error) {
	entries, err := os.ReadDir(townRoot)
	if err != nil {
		return nil, fmt.Errorf("reading seat town %s: %w", townRoot, err)
	}
	for _, e := range entries {
		if !e.IsDir() || config.IsTownLevelDir(e.Name()) {
			continue
		}
		path := filepath.Join(townRoot, e.Name(), "settings", "config.json")
		settings, err := config.LoadRigSettings(path)
		switch {
		case err == nil:
			return settings, nil
		case errors.Is(err, config.ErrNotFound):
			continue
		default:
			return nil, fmt.Errorf("seat settings %s: %w", path, err)
		}
	}
	return nil, nil
}
