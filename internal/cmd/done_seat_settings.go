package cmd

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// seatPresubmitCommand returns merge_queue.seat_presubmit_command from the
// settings file of the rig whose directory holds cwd, or "" when cwd is not
// inside a file-mode seat, is in no rig directory, or that rig has no file. It deliberately leaves out
// the rig-root and repo-committed tiers: a repo-committed key must not turn the
// check on for every seat (gt-swg32t). A file that cannot be read or decoded is
// an error naming it.
func seatPresubmitCommand(cwd string) (string, error) {
	root, err := taskfile.FindSeatRoot(cwd)
	if err != nil || root == "" {
		return "", err
	}
	settings, err := seatRigSettings(filepath.Join(root, taskfile.SeatTownDir), cwd)
	if err != nil || settings == nil || settings.MergeQueue == nil {
		return "", err
	}
	return settings.MergeQueue.SeatPresubmitCommand, nil
}

// seatRigSettings is the settings file of the rig whose directory holds cwd in
// the seat's sandbox town, never another rig's. It is nil when cwd is in no rig
// directory or that rig has no settings/config.json.
func seatRigSettings(townRoot, cwd string) (*config.RigSettings, error) {
	rig := seatRigName(townRoot, cwd)
	if rig == "" {
		return nil, nil
	}
	path := filepath.Join(townRoot, rig, "settings", "config.json")
	settings, err := config.LoadRigSettings(path)
	if errors.Is(err, config.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("seat settings %s: %w", path, err)
	}
	return settings, nil
}

// seatRigName is the first path element of cwd below townRoot: the rig the
// seat's worktree belongs to. FindSeatRoot has already refused a cwd outside
// townRoot. It is "" for cwd at the town root or in a town-level directory.
func seatRigName(townRoot, cwd string) string {
	rest := strings.TrimPrefix(filepath.Clean(cwd), filepath.Clean(townRoot)+string(filepath.Separator))
	if rest == filepath.Clean(cwd) {
		return ""
	}
	rig, _, _ := strings.Cut(rest, string(filepath.Separator))
	if config.IsTownLevelDir(rig) {
		return ""
	}
	return rig
}
