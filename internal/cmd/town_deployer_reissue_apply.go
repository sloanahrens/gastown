package cmd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// The apply and policy identities' csr and kubeconfig run as the deployer user through sudo (gt-lq2la8).
const (
	reissueDeployerGT   = "/usr/local/libexec/gt-deployer/gt"
	reissueDeployerUser = "gt-deployer"
	// The policy kubeconfig is built from reissueDeployerHome so the hygiene scan sees no second literal home path.
	reissuePolicyKubeconfig = reissueDeployerHome + "/gt-deployer-policy.kubeconfig"
)

// reissueApply is the apply and policy identities' Maker and Writer. run is the exec step.
type reissueApply struct {
	run      func(*exec.Cmd) error
	server   string
	readCA   func() ([]byte, error)
	caParent string
}

// newReissueApply is the apply and policy identities' Maker and Writer as the reissue runs them.
func newReissueApply(server string, readCA func() ([]byte, error), caParent string) reissueApply {
	return reissueApply{run: (*exec.Cmd).Run, server: server, readCA: readCA, caParent: caParent}
}

var _ reissueMaker = reissueApply{}
var _ reissueWriter = reissueApply{}

// Make backs up the identity's kubeconfig as the deployer user, then runs csr into the directory for stamp.
func (a reissueApply) Make(ctx context.Context, id deployercred.Identity, days int, stamp string) ([]byte, string, error) {
	if id != deployercred.IdentityApply && id != deployercred.IdentityPolicy {
		return nil, "", fmt.Errorf("%s is not the apply or policy identity", id)
	}
	kubeconfig, newDir := reissueApplyKubeconfig, reissueDeployerHome+"/.gt/deployer-"+stamp
	if id == deployercred.IdentityPolicy {
		kubeconfig, newDir = reissuePolicyKubeconfig, reissueDeployerHome+"/.gt/deployer-policy-"+stamp
	}
	if _, err := a.runAsDeployer(ctx, nil, reissueCp, "-p", kubeconfig, kubeconfig+".before-"+stamp); err != nil {
		return nil, "", fmt.Errorf("%s: back up the kubeconfig: %w", id, err)
	}
	csr, err := a.runAsDeployer(ctx, nil, reissueDeployerGT, "town", "deployer", "csr", "--as-user", reissueDeployerUser, "--name", string(id), "--days", strconv.Itoa(days), "--dir", newDir)
	if err != nil {
		return nil, "", fmt.Errorf("%s: make the signing request: %w", id, err)
	}
	return csr, newDir, nil
}

// Write places the cluster CA, runs the kubeconfig verb with --ca naming it, and removes the CA on every exit after placement.
func (a reissueApply) Write(ctx context.Context, id deployercred.Identity, newDir string, certPEM []byte) (string, error) {
	if id != deployercred.IdentityApply && id != deployercred.IdentityPolicy {
		return "", fmt.Errorf("%s is not the apply or policy identity", id)
	}
	ca, err := a.readCA()
	if err != nil {
		return "", fmt.Errorf("%s: read the cluster CA: %w", id, err)
	}
	caPath, cleanup, err := placeClusterCA(os.OpenFile, os.Chmod, a.caParent, "gt-reissue-ca-"+filepath.Base(newDir), ca)
	if err != nil {
		return "", fmt.Errorf("%s: place the cluster CA: %w", id, err)
	}
	defer cleanup()
	args := []string{"town", "deployer", "kubeconfig", "--as-user", reissueDeployerUser, "--name", string(id), "--dir", newDir, "--server", a.server, "--ca", caPath, "--cert", "/dev/stdin"}
	if _, err := a.runAsDeployer(ctx, certPEM, reissueDeployerGT, args...); err != nil {
		return "", fmt.Errorf("%s: write the kubeconfig: %w", id, err)
	}
	return filepath.Join(newDir, deployerNamedKubeconfig(id)), nil
}

// runAsDeployer runs program through sudo as the deployer user and returns its stdout.
// The error names the exit code only: stderr is dropped, as colimaFetcher drops it.
func (a reissueApply) runAsDeployer(ctx context.Context, stdin []byte, program string, args ...string) ([]byte, error) {
	argv := append([]string{reissueSudo, "-u", reissueDeployerUser, program}, args...)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stdout bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(stdin), &stdout, io.Discard
	if err := a.run(cmd); err != nil {
		return nil, fmt.Errorf("exited %d", exitCodeOf(err))
	}
	return stdout.Bytes(), nil
}
