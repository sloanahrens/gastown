package cmd

import (
	"context"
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

func rigAddAfterWorkspace(undo rigAddUndo, townRoot, name, prefix, dir string, gatewayErr, identityErr error) error {
	if gatewayErr == nil && identityErr == nil {
		return nil
	}
	stepErr := gatewayErr
	if stepErr == nil {
		stepErr = identityErr
	}
	return errors.Join(fmt.Errorf("rig add: %w; rig directory %s and its Dolt database were left in place", stepErr, dir), undo.run(townRoot, name, prefix))
}

// rigAddContinue undoes the registration when the gateway or identity step failed
// (rigAddAfterWorkspace) and returns that error without running tail, the rest of
// gt rig add. Otherwise it runs tail and returns its error.
func rigAddContinue(undo rigAddUndo, townRoot, name, prefix, dir string, gatewayErr, identityErr error, tail func() error) error {
	if err := rigAddAfterWorkspace(undo, townRoot, name, prefix, dir, gatewayErr, identityErr); err != nil {
		return err
	}
	return tail()
}

// rigAdoptAfterIdentity pushes the town copy to the gateway for an adopted rig with a
// beads prefix, then continues as rigAddContinue does. A rig with no prefix has no
// beads database to push, so it skips the push.
func rigAdoptAfterIdentity(ctx context.Context, w rigAddWorkspace, undo rigAddUndo, townRoot, name, prefix, dir string, identityErr error, tail func() error) error {
	var gatewayErr error
	if prefix != "" {
		gatewayErr = w.pushWorkspace(ctx, townRoot, name)
	}
	return rigAddContinue(undo, townRoot, name, prefix, dir, gatewayErr, identityErr, tail)
}
