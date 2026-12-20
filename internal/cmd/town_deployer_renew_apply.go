package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// renewApplyLocal is the apply identity's Maker and Writer when the deployer
// account renews its own certificate: the apply key lives in that account's
// home, so the new key and kubeconfig are made there, as that account (gt-xxpur6).
type renewApplyLocal struct {
	home, server string
	ca           []byte
	base         deployerEnv
}

// renewApplyAllowed refuses any identity but apply, and any --as-user but the
// deployer account. The running login is checked by runTownDeployerCSRIn and
// runTownDeployerKubeconfigIn, which both methods reach.
func renewApplyAllowed(env deployerEnv, id deployercred.Identity) error {
	if id != deployercred.IdentityApply {
		return fmt.Errorf("%s is not the apply identity", id)
	}
	if env.asUser != reissueDeployerUser {
		return fmt.Errorf("gt-deployer-apply renews only as the deployer account: --as-user is %q", env.asUser)
	}
	return nil
}

func (l renewApplyLocal) Make(_ context.Context, id deployercred.Identity, days int, stamp string) ([]byte, string, error) {
	if err := renewApplyAllowed(l.base, id); err != nil {
		return nil, "", err
	}
	if stamp == "." || stamp == ".." || filepath.Base(stamp) != stamp {
		return nil, "", fmt.Errorf("%s: the stamp %q is not a path component", id, stamp)
	}
	newDir := filepath.Join(l.home, ".gt", "deployer-"+stamp)
	// Only a definite not-exist lets the Maker create the directory.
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

func (l renewApplyLocal) Write(_ context.Context, id deployercred.Identity, newDir string, certPEM []byte) (string, error) {
	if err := renewApplyAllowed(l.base, id); err != nil {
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
