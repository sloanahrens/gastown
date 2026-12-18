package cmd

import (
	"errors"
	"io"
	"os/exec"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// productionReissueEnv builds the first seams of the real break-glass window:
// the Fetcher, Probe, ttyConfirm, MaxLifetime and Issue. Kube, Maker, Writer,
// Switcher and the cluster-CA reader stay nil until 7b/10 and 7c/10, so it
// returns "not wired". dir is the break-glass directory the Kube opens in 7b/10.
func productionReissueEnv(dir string) (reissueEnv, deployerreissue.Fetcher, func(string) ([]byte, error), error) {
	env := reissueEnv{
		Probe:       newKubeconfigProbe((*exec.Cmd).Run),
		Confirm:     ttyConfirm(func() (io.ReadWriteCloser, error) { return openTTYAt("/dev/tty") }),
		MaxLifetime: deployercred.MaxLifetime,
		Issue:       deployerreissue.Issue,
	}
	return env, colimaFetcher((*exec.Cmd).Run), nil, errors.New("not wired")
}
