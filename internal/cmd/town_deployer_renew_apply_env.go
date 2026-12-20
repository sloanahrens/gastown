package cmd

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// applyRenewEnv is the seams of gt-deployer-apply's renewal run as the deployer
// account (gt-xxpur6): the new key and kubeconfig are made in that account's home,
// the switch is the self switcher, and Kube reads the identity's own kubeconfig
// through breakGlassKube, never the break-glass credential. readCA is the cluster
// CA the Writer embeds.
func applyRenewEnv(home string, run func(*exec.Cmd) error, current func() (*user.User, error), readCA func() ([]byte, error)) (reissueEnv, error) {
	if _, err := current(); err != nil {
		return reissueEnv{}, fmt.Errorf("reading the running login: %w", err)
	}
	ca, err := readCA()
	if err != nil {
		return reissueEnv{}, fmt.Errorf("reading the cluster CA: %w", err)
	}
	local := renewApplyLocal{home: home, server: forwardedServer, ca: ca, base: deployerEnv{asUser: reissueDeployerUser, getenv: os.Getenv, current: current, fs: deployercred.Disk{}, readFile: os.ReadFile, write: os.WriteFile, out: io.Discard}}
	return reissueEnv{Maker: local, Writer: local, Probe: newKubeconfigProbe(run), Kube: breakGlassKube(reissueApplyKubeconfig, run), Confirm: func(string) (bool, error) { return true, nil }, MaxLifetime: deployercred.MaxLifetime, Issue: deployerreissue.Renew, Switcher: newDeployerSelfSwitcher()}, nil
}

// applyKubeconfigEnv is applyRenewEnv with the cluster CA read from the apply kubeconfig.
func applyKubeconfigEnv(home string, run func(*exec.Cmd) error, current func() (*user.User, error)) (reissueEnv, error) {
	return applyRenewEnv(home, run, current, func() ([]byte, error) { return readClusterCA(reissueApplyKubeconfig) })
}
