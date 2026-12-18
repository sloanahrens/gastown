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

func reissueLocalIdentity(id deployercred.Identity) error {
	if id != deployercred.IdentityOps && id != deployercred.IdentityBirdRead {
		return fmt.Errorf("%s is not an ops or bird-read identity", id)
	}
	return nil
}

func (l reissueLocal) Make(_ context.Context, id deployercred.Identity, days int, stamp string) ([]byte, string, error) {
	if err := reissueLocalIdentity(id); err != nil {
		return nil, "", err
	}
	env := l.base
	if stamp == "." || stamp == ".." || filepath.Base(stamp) != stamp {
		return nil, "", fmt.Errorf("%s: the stamp %q is not a path component", id, stamp)
	}
	newDir := filepath.Join(l.home, "gt/.runtime/overseer", strings.TrimPrefix(string(id), "gt-")+"-"+stamp)
	// Lstat fails for a missing directory and for one it cannot read; only a
	// definite not-exist lets the Maker create it, so any other error refuses.
	if _, err := l.base.fs.Lstat(newDir); !os.IsNotExist(err) {
		if err == nil {
			err = os.ErrExist
		}
		return nil, "", fmt.Errorf("%s: the new directory %s must not exist: %w", id, newDir, err)
	}
	var out strings.Builder
	env.command, env.out = "csr", &out
	if err := runTownDeployerCSRIn(townDeployerCSREnv{deployerEnv: env, name: string(id), days: days, dir: newDir}); err != nil {
		return nil, "", fmt.Errorf("%s: make the signing request: %w", id, err)
	}
	return []byte(out.String()), newDir, nil
}

// reissueLocalRead serves the cluster CA and the new certificate at their paths
// and refuses every other path.
func reissueLocalRead(ca string, caPEM []byte, cert string, certPEM []byte) func(string) ([]byte, error) {
	files := map[string][]byte{ca: caPEM, cert: certPEM}
	return func(p string) ([]byte, error) {
		data, ok := files[p]
		if !ok {
			return nil, fmt.Errorf("read %s: not the cluster CA or the new certificate", p)
		}
		return data, nil
	}
}
func (l reissueLocal) Write(_ context.Context, id deployercred.Identity, newDir string, certPEM []byte) (string, error) {
	if err := reissueLocalIdentity(id); err != nil {
		return "", err
	}
	ca, cert := filepath.Join(newDir, "ca.crt"), filepath.Join(newDir, deployerNamedCert(id))
	env := townDeployerKubeconfigEnv{deployerEnv: l.base, name: string(id), dir: newDir, server: l.server, ca: ca, cert: cert}
	env.command, env.readFile = "kubeconfig", reissueLocalRead(ca, l.ca, cert, certPEM)
	if err := runTownDeployerKubeconfigIn(env); err != nil {
		return "", fmt.Errorf("%s: write the kubeconfig: %w", id, err)
	}
	return filepath.Join(newDir, deployerNamedKubeconfig(id)), nil
}
