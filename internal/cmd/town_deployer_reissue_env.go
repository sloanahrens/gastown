package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// forwardedServer is the control cluster's API through the local forward;
// reissueCAParent is a sticky directory the operator can create in and gt-deployer can traverse.
const (
	forwardedServer = "https://127.0.0.1:64459"
	reissueCAParent = "/Users/Shared"
)

// reissueDispatch is the Maker and Writer: apply and policy go to the sudo-form pair, ops and bird-read to the in-process pair.
type reissueDispatch struct {
	apply  reissueApply
	local  reissueLocal
	readCA func() ([]byte, error)
}

func (d reissueDispatch) Make(ctx context.Context, id deployercred.Identity, days int, stamp string) ([]byte, string, error) {
	if id == deployercred.IdentityApply || id == deployercred.IdentityPolicy {
		return d.apply.Make(ctx, id, days, stamp)
	}
	return d.local.Make(ctx, id, days, stamp)
}

func (d reissueDispatch) Write(ctx context.Context, id deployercred.Identity, newDir string, certPEM []byte) (string, error) {
	if id == deployercred.IdentityApply || id == deployercred.IdentityPolicy {
		return d.apply.Write(ctx, id, newDir, certPEM)
	}
	ca, err := d.readCA()
	if err != nil {
		return "", fmt.Errorf("%s: read the cluster CA: %w", id, err)
	}
	local := d.local
	local.ca = ca
	return local.Write(ctx, id, newDir, certPEM)
}

// productionReissueEnv builds the real break-glass window's seams, the Switcher over the running login's home directory.
func productionReissueEnv(dir string) (reissueEnv, deployerreissue.Fetcher, func(string) ([]byte, error), error) {
	return productionReissueEnvWith(dir, (*exec.Cmd).Run, user.Current)
}

// productionReissueEnvWith is productionReissueEnv with its exec step and login lookup passed in.
func productionReissueEnvWith(dir string, run func(*exec.Cmd) error, current func() (*user.User, error)) (reissueEnv, deployerreissue.Fetcher, func(string) ([]byte, error), error) {
	u, err := current()
	if err != nil {
		return reissueEnv{}, nil, nil, fmt.Errorf("reading the running login: %w", err)
	}
	readCA := func() ([]byte, error) { return readClusterCA(filepath.Join(dir, deployerreissue.BreakGlassFileName)) }
	apply := newReissueApply(forwardedServer, readCA, reissueCAParent)
	apply.run = run
	local := reissueLocal{home: u.HomeDir, server: forwardedServer, base: deployerEnv{asUser: u.Username, getenv: os.Getenv, current: current, fs: deployercred.Disk{}, readFile: os.ReadFile, write: os.WriteFile, out: io.Discard}}
	disp := reissueDispatch{apply: apply, local: local, readCA: readCA}
	env := reissueEnv{
		Maker:       disp,
		Writer:      disp,
		Probe:       newKubeconfigProbe(run),
		Kube:        breakGlassKube(filepath.Join(dir, deployerreissue.BreakGlassFileName), run),
		Confirm:     ttyConfirm(func() (io.ReadWriteCloser, error) { return openTTYAt("/dev/tty") }),
		MaxLifetime: deployercred.MaxLifetime,
		Issue:       deployerreissue.Issue,
		Switcher:    newReissueSwitcher(u.HomeDir),
	}
	return env, colimaFetcher(run), readClusterCA, nil
}
