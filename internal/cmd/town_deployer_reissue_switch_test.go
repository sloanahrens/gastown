package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

const (
	reissueSwitchTestStamp           = "20261218T183005Z"
	reissueSwitchTestApplyKubeconfig = "/Users/gt-deployer/gt-deployer-apply.kubeconfig"
)

type reissueSwitchTestEnv struct {
	newDir, certs, overseer, old string
	calls                        [][]string
	renames                      [][2]string
	failAt                       int
	sw                           *reissueSwitcher
}

func (e *reissueSwitchTestEnv) run(_ context.Context, program string, args ...string) error {
	e.calls = append(e.calls, append([]string{program}, args...))
	if len(e.calls)-1 == e.failAt {
		return os.ErrClosed
	}
	return nil
}
func newReissueSwitchTestEnv(t *testing.T) *reissueSwitchTestEnv {
	home := t.TempDir()
	e := &reissueSwitchTestEnv{newDir: filepath.Join(home, "new"), old: filepath.Join(home, "old"),
		certs: filepath.Join(home, ".config/gt/deployer-certs"), overseer: filepath.Join(home, "gt/.runtime/overseer"), failAt: -1}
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
	e.sw.now = func() time.Time { return time.Date(2026, 12, 18, 13, 30, 5, 0, time.FixedZone("test", -5*60*60)) }
	return e
}
func reissueSwitchTestBackupPath() string {
	return reissueSwitchTestApplyKubeconfig + ".before-" + reissueSwitchTestStamp
}
func reissueSwitchTestApplyArgv(e *reissueSwitchTestEnv) [][]string {
	return [][]string{
		{"sudo", "-u", "gt-deployer", "/bin/cp", "-p", reissueSwitchTestApplyKubeconfig, reissueSwitchTestBackupPath()},
		{"sudo", "-u", "gt-deployer", "/bin/cp", "-p", filepath.Join(e.newDir, deployerNamedKubeconfig(deployercred.IdentityApply)), reissueSwitchTestApplyKubeconfig},
	}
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
func reissueSwitchTestWantCalls(t *testing.T, got, want [][]string) {
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ran %v; want %v", got, want)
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
func TestTownDeployerReissueSwitchApplyBacksUpThenCopies(t *testing.T) {
	t.Parallel()
	e := newReissueSwitchTestEnv(t)
	if err := e.sw.Switch(t.Context(), deployercred.IdentityApply, e.newDir); err != nil {
		t.Fatalf("Switch(apply) = %v", err)
	}
	reissueSwitchTestWantCalls(t, e.calls, reissueSwitchTestApplyArgv(e))
	reissueSwitchTestWantFile(t, filepath.Join(e.certs, deployerNamedCert(deployercred.IdentityApply)), "new "+string(deployercred.IdentityApply))
	for _, id := range []deployercred.Identity{deployercred.IdentityOps, deployercred.IdentityBirdRead} {
		reissueSwitchTestWantFile(t, filepath.Join(e.certs, deployerNamedCert(id)), "old "+string(id))
		reissueSwitchTestWantLink(t, filepath.Join(e.overseer, strings.TrimPrefix(string(id), "gt-")+"-current"), e.old)
	}
}
func TestTownDeployerReissueSwitchErrorRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, id, breakIt string
		calls             int
		want              func(*reissueSwitchTestEnv) string
	}{
		{"missing current link", "gt-deployer-ops", "unlink", 0, func(e *reissueSwitchTestEnv) string {
			link := filepath.Join(e.overseer, "deployer-ops-current")
			_, err := os.Readlink(link)
			return fmt.Sprintf("gt-deployer-ops: read the current link %s: %v", link, err)
		}},
		{"symlink creation fails", "gt-deployer-ops", "occupy", 0, func(e *reissueSwitchTestEnv) string {
			link := filepath.Join(e.overseer, "deployer-ops-current")
			err := os.Symlink(e.newDir, link+".new")
			return fmt.Sprintf("gt-deployer-ops: switch failed: %v; to go back point %s at %s", err, link, e.old)
		}},
		{"certificate copy error prints way back", "gt-deployer-ops", "rm-new-ops", 0, func(e *reissueSwitchTestEnv) string {
			link := filepath.Join(e.overseer, "deployer-ops-current")
			_, err := os.ReadFile(filepath.Join(e.newDir, deployerNamedCert(deployercred.IdentityOps)))
			return fmt.Sprintf("gt-deployer-ops: switch failed: %v; to go back point %s at %s", err, link, e.old)
		}},
		{"rename fails keeps old link", "gt-deployer-ops", "deny-rename", 0, func(e *reissueSwitchTestEnv) string {
			link := filepath.Join(e.overseer, "deployer-ops-current")
			return fmt.Sprintf("gt-deployer-ops: switch failed: %v; to go back point %s at %s", os.ErrPermission, link, e.old)
		}},
		{"apply backup fails stops unchanged", "gt-deployer-apply", "fail-backup", 1, func(*reissueSwitchTestEnv) string {
			return "gt-deployer-apply: back up the kubeconfig: " + os.ErrClosed.Error()
		}},
		{"apply copy error prints way back", "gt-deployer-apply", "fail-copy", 2, func(*reissueSwitchTestEnv) string {
			return fmt.Sprintf("gt-deployer-apply: switch failed: %v; the way back is %s", os.ErrClosed, reissueSwitchTestBackupPath())
		}},
		{"apply cert copy error prints way back", "gt-deployer-apply", "rm-new-apply", 2, func(e *reissueSwitchTestEnv) string {
			_, err := os.ReadFile(filepath.Join(e.newDir, deployerNamedCert(deployercred.IdentityApply)))
			return fmt.Sprintf("gt-deployer-apply: switch failed: %v; the way back is %s", err, reissueSwitchTestBackupPath())
		}},
		{"policy refuses", "gt-deployer-policy", "", 0, func(*reissueSwitchTestEnv) string {
			return "gt-deployer-policy is not a reissue identity"
		}},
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
				e.sw.rename = func(old, new string) error {
					e.renames = append(e.renames, [2]string{old, new})
					return os.ErrPermission
				}
			case "fail-backup":
				e.failAt = 0
			case "fail-copy":
				e.failAt = 1
			}
			err := e.sw.Switch(t.Context(), deployercred.Identity(tc.id), e.newDir)
			want := tc.want(e)
			if err == nil || err.Error() != want {
				t.Fatalf("Switch(%s) = %v; want error %q", tc.id, err, want)
			}
			if len(e.calls) != tc.calls {
				t.Fatalf("Switch(%s) ran %d commands %v; want %d", tc.id, len(e.calls), e.calls, tc.calls)
			}
			switch tc.breakIt {
			case "fail-backup":
				reissueSwitchTestWantCalls(t, e.calls, reissueSwitchTestApplyArgv(e)[:1])
			case "fail-copy", "rm-new-apply":
				reissueSwitchTestWantCalls(t, e.calls, reissueSwitchTestApplyArgv(e))
			case "deny-rename":
				link := filepath.Join(e.overseer, "deployer-ops-current")
				if len(e.renames) != 1 || e.renames[0] != [2]string{link + ".new", link} {
					t.Fatalf("rename called %v; want once on %s.new over %s", e.renames, link, link)
				}
			}
			if tc.id == "gt-deployer-ops" && tc.breakIt != "unlink" {
				reissueSwitchTestWantLink(t, filepath.Join(e.overseer, "deployer-ops-current"), e.old)
			}
			if tc.id == "gt-deployer-apply" {
				reissueSwitchTestWantFile(t, filepath.Join(e.certs, deployerNamedCert(deployercred.IdentityApply)), "old "+string(deployercred.IdentityApply))
				reissueSwitchTestWantLink(t, filepath.Join(e.overseer, "deployer-ops-current"), e.old)
				reissueSwitchTestWantLink(t, filepath.Join(e.overseer, "bird-read-current"), e.old)
			}
		})
	}
}
