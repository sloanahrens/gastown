package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// seatPresubmitCommand returns the pre-submit command the seat's own copy of its
// rig settings names (merge_queue.seat_presubmit_command), or "" when the rig
// names none or cwd is not inside a file-mode seat. The settings file is read
// here as well as through rig.ResolveMergeQueueConfig, which drops a local tier
// it cannot read, so an unreadable or undecodable file is an error naming it.
func seatPresubmitCommand(cwd string) (string, error) {
	root, err := taskfile.FindSeatRoot(cwd)
	if err != nil || root == "" {
		return "", err
	}
	townRoot := filepath.Join(root, taskfile.SeatTownDir)
	rigName, err := seatRigName(townRoot)
	if err != nil || rigName == "" {
		return "", err
	}
	settingsPath := filepath.Join(townRoot, rigName, "settings", "config.json")
	if _, err := config.LoadRigSettings(settingsPath); err != nil {
		return "", fmt.Errorf("seat settings %s: %w", settingsPath, err)
	}
	mq := rig.ResolveMergeQueueConfig(townRoot, rigName)
	if mq == nil {
		return "", nil
	}
	return mq.SeatPresubmitCommand, nil
}

// seatRigName is the seat's own rig: the first rig directory under its sandbox
// town that carries settings/config.json. The skeleton writes that file for the
// seat's rig alone, and the rigs it routes to get beads metadata only. It is ""
// when no rig directory has one.
func seatRigName(townRoot string) (string, error) {
	entries, err := os.ReadDir(townRoot)
	if err != nil {
		return "", fmt.Errorf("reading seat town %s: %w", townRoot, err)
	}
	for _, e := range entries {
		if !e.IsDir() || config.IsTownLevelDir(e.Name()) {
			continue
		}
		_, err := os.Stat(filepath.Join(townRoot, e.Name(), "settings", "config.json"))
		switch {
		case err == nil:
			return e.Name(), nil
		case !errors.Is(err, fs.ErrNotExist):
			return "", fmt.Errorf("reading seat settings under %s: %w", townRoot, err)
		}
	}
	return "", nil
}
