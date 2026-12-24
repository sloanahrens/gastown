package cmd

import (
	"errors"
	"fmt"
	"path/filepath"
	"syscall"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/rig"
)

// rigDirectiveBuildRig is the rig whose repo the binary is built from: its
// layer deploys from the build commit, so a roll never puts new rules under
// old code.
const rigDirectiveBuildRig = "gastown"

// rigDirectiveDeployer returns the per-rig deploy the entrypoint's loop runs:
// the build rig reads the binary's build commit and other rigs their main; a
// build commit that cannot be named is an error, never main.
func rigDirectiveDeployer(open rig.RepoFileOpener, buildCommit func() (string, error)) func(townRoot, rigName string) ([]string, error) {
	return func(townRoot, rigName string) ([]string, error) {
		if rigName != rigDirectiveBuildRig {
			return rig.DeployRigDirectives(open, townRoot, rigName)
		}
		rev, err := buildCommit()
		if err != nil {
			return nil, fmt.Errorf("rig %s: resolving the build commit: %w", rigName, err)
		}
		return rig.DeployRigDirectivesAt(open, townRoot, rigName, rev)
	}
}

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
