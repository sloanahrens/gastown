package cmd

import (
	"errors"
	"io"
	"os/exec"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// productionReissueEnv builds the real break-glass window's seams: the Fetcher,
// Probe, Kube over dir's break-glass file, ttyConfirm, MaxLifetime, Issue and
// readClusterCA; Maker, Writer and Switcher stay nil until 7c/10 ("not wired").
func productionReissueEnv(dir string) (reissueEnv, deployerreissue.Fetcher, func(string) ([]byte, error), error) {
	return productionReissueEnvWith(dir, (*exec.Cmd).Run)
}

// productionReissueEnvWith is productionReissueEnv with its exec step passed in.
func productionReissueEnvWith(dir string, run func(*exec.Cmd) error) (reissueEnv, deployerreissue.Fetcher, func(string) ([]byte, error), error) {
	env := reissueEnv{
		Probe:       newKubeconfigProbe(run),
		Kube:        breakGlassKube(filepath.Join(dir, deployerreissue.BreakGlassFileName), run),
		Confirm:     ttyConfirm(func() (io.ReadWriteCloser, error) { return openTTYAt("/dev/tty") }),
		MaxLifetime: deployercred.MaxLifetime,
		Issue:       deployerreissue.Issue,
	}
	return env, colimaFetcher(run), readClusterCA, errors.New("not wired")
}
