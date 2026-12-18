package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/deployercred"
)

type reissueLocal struct {
	home, server string
	ca           []byte
	base         deployerEnv
}

func (l reissueLocal) Make(_ context.Context, id deployercred.Identity, days int, stamp string) ([]byte, string, error) {
	newDir := filepath.Join(l.home, "gt/.runtime/overseer", strings.TrimPrefix(string(id), "gt-")+"-"+stamp)
	if _, err := l.base.fs.Lstat(newDir); !os.IsNotExist(err) {
		if err == nil {
			err = os.ErrExist
		}
		return nil, "", fmt.Errorf("%s: the new directory %s must not exist: %w", id, newDir, err)
	}
	var out strings.Builder
	env := l.base
	env.command, env.out = "csr", &out
	if err := runTownDeployerCSRIn(townDeployerCSREnv{deployerEnv: env, name: string(id), days: days, dir: newDir}); err != nil {
		return nil, "", fmt.Errorf("%s: make the signing request: %w", id, err)
	}
	return []byte(out.String()), newDir, nil
}
func (l reissueLocal) Write(_ context.Context, id deployercred.Identity, newDir string, certPEM []byte) (string, error) {
	ca, cert := filepath.Join(newDir, "ca.crt"), filepath.Join(newDir, deployerNamedCert(id))
	env := townDeployerKubeconfigEnv{deployerEnv: l.base, name: string(id), dir: newDir, server: l.server, ca: ca, cert: cert}
	env.command, env.readFile = "kubeconfig", func(p string) ([]byte, error) { return map[string][]byte{ca: l.ca, cert: certPEM}[p], nil }
	if err := runTownDeployerKubeconfigIn(env); err != nil {
		return "", fmt.Errorf("%s: write the kubeconfig: %w", id, err)
	}
	return filepath.Join(newDir, deployerNamedKubeconfig(id)), nil
}
