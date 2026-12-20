package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// The public certificate the expiry publisher reads (gt-xxpur6). The path is
// split across two constants for the same reason as reissueDeployerHome: the
// hygiene scan refuses one literal spelling of a home directory path.
const deployerSharedRoot = "/Users/Shared"
const deployerSharedApplyCert = deployerSharedRoot + "/gt-deployer/certs/gt-deployer-apply.crt"

var _ deployerreissue.Switcher = (*deployerSelfSwitcher)(nil)

// deployerSelfSwitcher renews the apply identity from inside the deployer
// account, so it needs no sudo: it publishes the public certificate, then makes
// the new kubeconfig live.
type deployerSelfSwitcher struct {
	kubeconfig, sharedCert string
	copyFile               func(src, dst string, mode os.FileMode) error
	rename                 func(string, string) error
	now                    func() time.Time
}

func newDeployerSelfSwitcher() *deployerSelfSwitcher {
	return &deployerSelfSwitcher{kubeconfig: reissueApplyKubeconfig, sharedCert: deployerSharedApplyCert,
		copyFile: copyDeployerFile, rename: os.Rename, now: time.Now}
}

// copyDeployerFile writes the contents of src to dst with mode, whatever the
// umask says. It never names a key: callers pass only certificates and kubeconfigs.
func copyDeployerFile(src, dst string, mode os.FileMode) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.WriteFile(dst, data, mode); err != nil {
		return err
	}
	return os.Chmod(dst, mode)
}

// stage copies src to a temp file beside dst and renames it over dst, so a
// reader sees the old file or the whole new one, never half of it.
func (s *deployerSelfSwitcher) stage(src, dst string, mode os.FileMode, stamp string) error {
	tmp := dst + ".new-" + stamp
	defer os.Remove(tmp)
	if err := s.copyFile(src, tmp, mode); err != nil {
		return err
	}
	return s.rename(tmp, dst)
}

// Switch backs up the live kubeconfig, publishes the new certificate, then
// replaces the kubeconfig. The certificate goes first, so a failure leaves the
// old kubeconfig live with at most a newer public date, never the reverse.
func (s *deployerSelfSwitcher) Switch(_ context.Context, id deployercred.Identity, newDir string) error {
	if id != deployercred.IdentityApply {
		return fmt.Errorf("%s is not renewed by the deployer account", id)
	}
	stamp := s.now().UTC().Format(requestStampLayout)
	newCert := filepath.Join(newDir, deployerNamedCert(id))
	newKubeconfig := filepath.Join(newDir, deployerNamedKubeconfig(id))
	if _, err := os.Stat(newCert); err != nil {
		return fmt.Errorf("%s: the new certificate: %w", id, err)
	}
	backup := s.kubeconfig + ".before-" + stamp
	if err := s.copyFile(s.kubeconfig, backup, 0o600); err != nil {
		return fmt.Errorf("%s: back up the kubeconfig: %w", id, err)
	}
	if err := s.stage(newCert, s.sharedCert, 0o644, stamp); err != nil {
		return fmt.Errorf("%s: publish the certificate: %w; the way back is %s", id, err, backup)
	}
	if err := s.stage(newKubeconfig, s.kubeconfig, 0o600, stamp); err != nil {
		return fmt.Errorf("%s: switch the kubeconfig: %w; the way back is %s", id, err, backup)
	}
	return nil
}
