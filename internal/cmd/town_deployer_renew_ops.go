package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

func opsRenewEnv(home string, run func(*exec.Cmd) error, current func() (*user.User, error)) (reissueEnv, error) {
	u, err := current()
	if err != nil {
		return reissueEnv{}, fmt.Errorf("reading the running login: %w", err)
	}
	kubeconfig := filepath.Join(home, "gt/.runtime/overseer", "deployer-ops-current", deployerNamedKubeconfig(deployercred.IdentityOps))
	local := reissueLocal{home: home, server: forwardedServer, base: deployerEnv{asUser: u.Username, getenv: os.Getenv, current: current, fs: deployercred.Disk{}, readFile: os.ReadFile, write: os.WriteFile, out: io.Discard}}
	disp := reissueDispatch{local: local, readCA: func() ([]byte, error) { return readClusterCA(kubeconfig) }}
	return reissueEnv{Maker: disp, Writer: disp, Probe: newKubeconfigProbe(run), Kube: breakGlassKube(kubeconfig, run), Confirm: func(string) (bool, error) { return true, nil }, MaxLifetime: deployercred.MaxLifetime, Issue: deployerreissue.Renew, Switcher: newReissueSwitcher(home)}, nil
}
func opsRenewIn(ctx context.Context, home func() (string, error), now func() time.Time, fsys deployercred.FS, run func(*exec.Cmd) error, current func() (*user.User, error), build func(string, func(*exec.Cmd) error, func() (*user.User, error)) (reissueEnv, error)) (time.Time, error) {
	h, err := home()
	if err != nil {
		return time.Time{}, fmt.Errorf("finding the home directory: %w", err)
	}
	env, err := build(h, run, current)
	if err != nil {
		return time.Time{}, err
	}
	stamp := now().UTC().Format("0102")
	newDir := filepath.Join(h, "gt/.runtime/overseer", "deployer-ops-"+stamp)
	if _, err := fsys.Lstat(newDir); !os.IsNotExist(err) {
		if err == nil {
			return time.Time{}, fmt.Errorf("gt-deployer-ops was renewed today: %s exists", newDir)
		}
		return time.Time{}, fmt.Errorf("checking %s: %w", newDir, err)
	}
	return reissueIdentity(ctx, env, deployercred.IdentityOps, stamp)
}
