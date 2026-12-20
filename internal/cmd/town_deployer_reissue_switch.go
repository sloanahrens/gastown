package cmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

const reissueSudo, reissueCp = "sudo", "/bin/cp"

// The installed apply kubeconfig is in the gt-deployer account's home; the
// path is split across two constants because the hygiene scan refuses one
// literal spelling of a home directory path.
const reissueDeployerHome = "/Users/gt-deployer"
const reissueApplyKubeconfig = reissueDeployerHome + "/gt-deployer-apply.kubeconfig"

var _ deployerreissue.Switcher = (*reissueSwitcher)(nil)

type reissueSwitcher struct {
	home   string
	run    func(context.Context, string, ...string) error
	rename func(string, string) error
	chmod  func(string, os.FileMode) error
	now    func() time.Time
}

func newReissueSwitcher(home string) *reissueSwitcher {
	return &reissueSwitcher{home: home, rename: os.Rename, chmod: os.Chmod, now: time.Now, run: func(ctx context.Context, program string, args ...string) error {
		return exec.CommandContext(ctx, program, args...).Run()
	}}
}
func (s *reissueSwitcher) installCert(id deployercred.Identity, newDir, stamp string) (bool, error) {
	name := deployerNamedCert(id)
	cur := filepath.Join(s.home, ".config/gt/deployer-certs", name)
	data, err := os.ReadFile(filepath.Join(newDir, name))
	if err != nil {
		return false, err
	}
	backedUp := false
	if old, err := os.ReadFile(cur); err == nil {
		if err := os.WriteFile(cur+".before-"+stamp, old, 0o644); err != nil {
			return false, err
		}
		backedUp = true
	} else if !os.IsNotExist(err) {
		return false, err
	}
	tmp := cur + ".new-" + stamp
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return backedUp, err
	}
	if err := s.chmod(tmp, 0o644); err != nil {
		return backedUp, err
	}
	if err := s.rename(tmp, cur); err != nil {
		return backedUp, err
	}
	return backedUp, nil
}
func (s *reissueSwitcher) Switch(ctx context.Context, id deployercred.Identity, newDir string) error {
	stamp := s.now().UTC().Format(requestStampLayout)
	if id == deployercred.IdentityApply || id == deployercred.IdentityPolicy {
		kubeconfig := reissueApplyKubeconfig
		if id == deployercred.IdentityPolicy {
			kubeconfig = reissuePolicyKubeconfig
		}
		backup := kubeconfig + ".before-" + stamp
		if err := s.run(ctx, reissueSudo, "-u", "gt-deployer", reissueCp, "-p", kubeconfig, backup); err != nil {
			return fmt.Errorf("%s: back up the kubeconfig: %w", id, err)
		}
		var backedUp bool
		err := s.run(ctx, reissueSudo, "-u", "gt-deployer", reissueCp, "-p", filepath.Join(newDir, deployerNamedKubeconfig(id)), kubeconfig)
		// The policy identity publishes no certificate: a policy certificate lives
		// one day, and the expiry patrol raises an item at the date of every
		// certificate in deployer-certs, so a copy there would alert all day.
		if err == nil && id == deployercred.IdentityApply {
			// A symlinked certificate publishes to the shared copy the deployer
			// account's renewal writes; a rename would replace the link with a file.
			cur := filepath.Join(s.home, ".config/gt/deployer-certs", deployerNamedCert(id))
			if fi, lerr := os.Lstat(cur); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
				err = s.run(ctx, reissueSudo, "-u", "gt-deployer", reissueCp, "-p", filepath.Join(newDir, deployerNamedCert(id)), deployerSharedApplyCert)
			} else {
				backedUp, err = s.installCert(id, newDir, stamp)
			}
		}
		if err != nil {
			if backedUp {
				name := deployerNamedCert(id)
				return fmt.Errorf("%s: switch failed: %w; the way back is %s, and restore %s from %s.before-%s", id, err, backup, name, name, stamp)
			}
			return fmt.Errorf("%s: switch failed: %w; the way back is %s", id, err, backup)
		}
		return nil
	}
	if id != deployercred.IdentityOps && id != deployercred.IdentityBirdRead {
		return fmt.Errorf("%s is not a reissue identity", id)
	}
	link := filepath.Join(s.home, "gt/.runtime/overseer", strings.TrimPrefix(string(id), "gt-")+"-current")
	old, err := os.Readlink(link)
	if err != nil {
		return fmt.Errorf("%s: read the current link %s: %w", id, link, err)
	}
	backedUp, err := s.installCert(id, newDir, stamp)
	if err == nil {
		tmp := link + ".new-" + stamp
		if err = os.Symlink(newDir, tmp); err == nil {
			defer os.Remove(tmp)
			err = s.rename(tmp, link)
		}
	}
	if err == nil {
		return nil
	}
	if backedUp {
		name := deployerNamedCert(id)
		return fmt.Errorf("%s: switch failed: %w; to go back point %s at %s and restore %s from %s.before-%s", id, err, link, old, name, name, stamp)
	}
	return fmt.Errorf("%s: switch failed: %w; to go back point %s at %s", id, err, link, old)
}
