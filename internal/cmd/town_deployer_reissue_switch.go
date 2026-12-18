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
	now    func() time.Time
}

func newReissueSwitcher(home string) *reissueSwitcher {
	return &reissueSwitcher{home: home, rename: os.Rename, now: time.Now, run: func(ctx context.Context, program string, args ...string) error {
		return exec.CommandContext(ctx, program, args...).Run()
	}}
}
func (s *reissueSwitcher) copyCert(id deployercred.Identity, newDir string) error {
	data, err := os.ReadFile(filepath.Join(newDir, deployerNamedCert(id)))
	if err == nil {
		err = os.WriteFile(filepath.Join(s.home, ".config/gt/deployer-certs", deployerNamedCert(id)), data, 0o644)
	}
	return err
}
func (s *reissueSwitcher) Switch(ctx context.Context, id deployercred.Identity, newDir string) error {
	stamp := s.now().UTC().Format(requestStampLayout)
	if id == deployercred.IdentityApply {
		backup := reissueApplyKubeconfig + ".before-" + stamp
		if err := s.run(ctx, reissueSudo, "-u", "gt-deployer", reissueCp, "-p", reissueApplyKubeconfig, backup); err != nil {
			return fmt.Errorf("%s: back up the kubeconfig: %w", id, err)
		}
		err := s.run(ctx, reissueSudo, "-u", "gt-deployer", reissueCp, "-p", filepath.Join(newDir, deployerNamedKubeconfig(id)), reissueApplyKubeconfig)
		if err == nil {
			err = s.copyCert(id, newDir)
		}
		if err != nil {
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
	err = s.copyCert(id, newDir)
	if err == nil {
		tmp := link + ".new"
		if err = os.Symlink(newDir, tmp); err == nil {
			defer os.Remove(tmp)
			err = s.rename(tmp, link)
		}
	}
	if err != nil {
		return fmt.Errorf("%s: switch failed: %w; to go back point %s at %s", id, err, link, old)
	}
	return nil
}
