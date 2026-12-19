package cmd

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
)

type rigAddUndo struct {
	removeRoute func(townRoot, prefix string) error
	deleteEntry func(path, name string) error
}

func processRigAddUndo() rigAddUndo {
	return rigAddUndo{removeRoute: beads.RemoveRoute, deleteEntry: config.DeleteRigEntry}
}

func (u rigAddUndo) run(townRoot, name, prefix string) error {
	if u.removeRoute == nil {
		return errors.New("rig add undo: removeRoute is nil")
	}
	if u.deleteEntry == nil {
		return errors.New("rig add undo: deleteEntry is nil")
	}
	var errs []error
	if err := u.removeRoute(townRoot, prefix+"-"); err != nil {
		errs = append(errs, fmt.Errorf("remove route: %w", err))
	}
	if err := u.deleteEntry(filepath.Join(townRoot, "mayor", "rigs.json"), name); err != nil {
		errs = append(errs, fmt.Errorf("delete rig entry: %w", err))
	}
	return errors.Join(errs...)
}
