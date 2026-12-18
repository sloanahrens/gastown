package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/deployercred"
)

type reissueSwitchTestEnv struct {
	newDir, certs, overseer, old string
	calls                        [][]string
	failRun                      bool
	sw                           *reissueSwitcher
}

func (e *reissueSwitchTestEnv) run(_ context.Context, program string, args ...string) error {
	e.calls = append(e.calls, append([]string{program}, args...))
	if e.failRun {
		return os.ErrClosed
	}
	return nil
}
func newReissueSwitchTestEnv(t *testing.T) *reissueSwitchTestEnv {
	home := t.TempDir()
	e := &reissueSwitchTestEnv{newDir: filepath.Join(home, "new"), old: filepath.Join(home, "old"),
		certs: filepath.Join(home, ".config/gt/deployer-certs"), overseer: filepath.Join(home, "gt/.runtime/overseer")}
	mustMkdirAll(t, e.newDir)
	mustMkdirAll(t, e.certs)
	for _, id := range []deployercred.Identity{deployercred.IdentityApply, deployercred.IdentityOps, deployercred.IdentityBirdRead} {
		writeFile(t, filepath.Join(e.certs, deployerNamedCert(id)), "old "+string(id))
		writeFile(t, filepath.Join(e.newDir, deployerNamedCert(id)), "new "+string(id))
	}
	writeFile(t, filepath.Join(e.newDir, deployerNamedKubeconfig(deployercred.IdentityApply)), "new kubeconfig")
	mustSymlink(t, e.old, filepath.Join(e.overseer, "deployer-ops-current"))
	mustSymlink(t, e.old, filepath.Join(e.overseer, "bird-read-current"))
	e.sw = newReissueSwitcher(home)
	e.sw.run = e.run
	return e
}
func reissueSwitchTestWantFile(t *testing.T, path, want string) {
	if got := string(readFile(t, path)); got != want {
		t.Fatalf("%s = %q; want %q", path, got, want)
	}
}
func reissueSwitchTestWantLink(t *testing.T, path, want string) {
	if got, err := os.Readlink(path); err != nil || got != want {
		t.Fatalf("%s = %q, err %v; want %q", path, got, err, want)
	}
}
func TestTownDeployerReissueSwitchLinkedChangesOnlyItsIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ id, link, other string }{
		{string(deployercred.IdentityOps), "deployer-ops-current", "bird-read-current"},
		{string(deployercred.IdentityBirdRead), "bird-read-current", "deployer-ops-current"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			e := newReissueSwitchTestEnv(t)
			if err := e.sw.Switch(t.Context(), deployercred.Identity(tc.id), e.newDir); err != nil {
				t.Fatalf("Switch(%s) = %v", tc.id, err)
			}
			reissueSwitchTestWantFile(t, filepath.Join(e.certs, deployerNamedCert(deployercred.Identity(tc.id))), "new "+tc.id)
			reissueSwitchTestWantLink(t, filepath.Join(e.overseer, tc.link), e.newDir)
			reissueSwitchTestWantLink(t, filepath.Join(e.overseer, tc.other), e.old)
			other := map[string]deployercred.Identity{"deployer-ops-current": deployercred.IdentityOps, "bird-read-current": deployercred.IdentityBirdRead}[tc.other]
			reissueSwitchTestWantFile(t, filepath.Join(e.certs, deployerNamedCert(other)), "old "+string(other))
			reissueSwitchTestWantFile(t, filepath.Join(e.certs, deployerNamedCert(deployercred.IdentityApply)), "old "+string(deployercred.IdentityApply))
		})
	}
}
func TestTownDeployerReissueSwitchApplyUsesSudoAndChangesOnlyItsCert(t *testing.T) {
	t.Parallel()
	e := newReissueSwitchTestEnv(t)
	if err := e.sw.Switch(t.Context(), deployercred.IdentityApply, e.newDir); err != nil {
		t.Fatalf("Switch(apply) = %v", err)
	}
	if len(e.calls) != 1 || strings.Join(e.calls[0], "\x00") != strings.Join([]string{reissueSudo, "-u", "gt-deployer", reissueCp, "-p", filepath.Join(e.newDir, deployerNamedKubeconfig(deployercred.IdentityApply)), reissueApplyKubeconfig}, "\x00") {
		t.Fatalf("apply ran %v; want sudo cp of %s over %s", e.calls, filepath.Join(e.newDir, deployerNamedKubeconfig(deployercred.IdentityApply)), reissueApplyKubeconfig)
	}
	reissueSwitchTestWantFile(t, filepath.Join(e.certs, deployerNamedCert(deployercred.IdentityApply)), "new "+string(deployercred.IdentityApply))
	for _, id := range []deployercred.Identity{deployercred.IdentityOps, deployercred.IdentityBirdRead} {
		reissueSwitchTestWantFile(t, filepath.Join(e.certs, deployerNamedCert(id)), "old "+string(id))
		reissueSwitchTestWantLink(t, filepath.Join(e.overseer, strings.TrimPrefix(string(id), "gt-")+"-current"), e.old)
	}
}
func TestTownDeployerReissueSwitchErrorRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, id, breakIt, back string }{
		{"missing current link", "gt-deployer-ops", "unlink", ""},
		{"symlink creation fails", "gt-deployer-ops", "occupy", "old"},
		{"certificate copy error prints way back", "gt-deployer-ops", "rm-new-ops", "old"},
		{"rename fails keeps old link", "gt-deployer-ops", "deny-rename", "old"},
		{"apply copy error prints way back", "gt-deployer-apply", "fail-run", ".before-"},
		{"apply cert copy error prints way back", "gt-deployer-apply", "rm-new-apply", ".before-"},
		{"policy refuses", "gt-deployer-policy", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newReissueSwitchTestEnv(t)
			switch tc.breakIt {
			case "unlink":
				os.Remove(filepath.Join(e.overseer, "deployer-ops-current"))
			case "occupy":
				writeFile(t, filepath.Join(e.overseer, "deployer-ops-current.new"), "taken")
			case "rm-new-ops":
				os.Remove(filepath.Join(e.newDir, deployerNamedCert(deployercred.IdentityOps)))
			case "rm-new-apply":
				os.Remove(filepath.Join(e.newDir, deployerNamedCert(deployercred.IdentityApply)))
			case "deny-rename":
				e.sw.rename = os.Link
			case "fail-run":
				e.failRun = true
			}
			err := e.sw.Switch(t.Context(), deployercred.Identity(tc.id), e.newDir)
			back := strings.Replace(tc.back, "old", e.old, 1)
			if err == nil || !strings.Contains(err.Error(), tc.id) || (back != "" && !strings.Contains(err.Error(), back)) {
				t.Fatalf("Switch(%s) = %v; want error naming it and way back %q", tc.id, err, back)
			}
			if tc.id == "gt-deployer-ops" && tc.breakIt != "unlink" {
				reissueSwitchTestWantLink(t, filepath.Join(e.overseer, "deployer-ops-current"), e.old)
			}
		})
	}
}
