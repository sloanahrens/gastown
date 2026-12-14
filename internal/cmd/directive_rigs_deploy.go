package cmd

import (
	"errors"
	"fmt"
	"path/filepath"
	"syscall"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
)

// deployAllRigDirectives deploys every rig's directive layer; a failed rig logs one warning and the rest still deploy.
func deployAllRigDirectives(townRoot string, dirNames func(string) ([]string, error), exists func(string) (bool, error), deploy func(townRoot, rigName string) ([]string, error), logf func(string, ...any)) error {
	names, err := dirNames(townRoot)
	if err != nil {
		return fmt.Errorf("list %s for rig directives: %w", townRoot, err)
	}
	for _, name := range names {
		if config.IsTownLevelDir(name) {
			continue
		}
		present, err := exists(constants.RigBareRepoPath(filepath.Join(townRoot, name)))
		if errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err == nil && present {
			_, err = deploy(townRoot, name)
		}
		if err != nil {
			logf("warning: rig %s directives not deployed: %v; the previous town copy stays", name, err)
		}
	}
	return nil
}
