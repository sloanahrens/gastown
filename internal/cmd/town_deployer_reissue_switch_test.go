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

const reissueSwitchTestStamp = "20261218T183005Z"

type reissueSwitchTestEnv struct {
	newDir, certs, overseer, old string
	calls                        [][]string
	renames                      [][2]string
	failAt                       int
	failRenameTo                 string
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
	e.sw.rename = func(old, new string) error {
		e.renames = append(e.renames, [2]string{old, new})
		if new == e.failRenameTo {
			return os.ErrPermission
		}
		return os.Rename(old, new)
	}
	e.sw.now = func() time.Time { return time.Date(2026, 12, 18, 13, 30, 5, 0, time.FixedZone("test", -5*60*60)) }
	return e
}
func (e *reissueSwitchTestEnv) certPath(id deployercred.Identity) string {
	return filepath.Join(e.certs, deployerNamedCert(id))
}
func reissueSwitchTestBackupPath() string {
	return reissueApplyKubeconfig + ".before-" + reissueSwitchTestStamp
}
func reissueSwitchTestOpsFail(e *reissueSwitchTestEnv, cause error, backedUp bool) string {
	link := filepath.Join(e.overseer, "deployer-ops-current")
	if !backedUp {
		return fmt.Sprintf("gt-deployer-ops: switch failed: %v; to go back point %s at %s", cause, link, e.old)
	}
	name := deployerNamedCert(deployercred.IdentityOps)
	return fmt.Sprintf("gt-deployer-ops: switch failed: %v; to go back point %s at %s and restore %s from %s.before-%s", cause, link, e.old, name, name, reissueSwitchTestStamp)
}
func reissueSwitchTestApplyArgv(e *reissueSwitchTestEnv) [][]string {
	return [][]string{
		{"sudo", "-u", "gt-deployer", "/bin/cp", "-p", reissueApplyKubeconfig, reissueSwitchTestBackupPath()},
		{"sudo", "-u", "gt-deployer", "/bin/cp", "-p", filepath.Join(e.newDir, deployerNamedKubeconfig(deployercred.IdentityApply)), reissueApplyKubeconfig},
	}
}
func reissueSwitchTestPolicyArgv(e *reissueSwitchTestEnv) [][]string {
	return [][]string{
		{"sudo", "-u", "gt-deployer", "/bin/cp", "-p", reissuePolicyKubeconfig, reissuePolicyKubeconfig + ".before-" + reissueSwitchTestStamp},
		{"sudo", "-u", "gt-deployer", "/bin/cp", "-p", filepath.Join(e.newDir, deployerNamedKubeconfig(deployercred.IdentityPolicy)), reissuePolicyKubeconfig},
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
func reissueSwitchTestWantNoFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s exists: %v", path, err)
	}
}
func reissueSwitchTestWantInstalled(t *testing.T, cert, want string) {
	t.Helper()
	reissueSwitchTestWantFile(t, cert, want)
	if info, err := os.Stat(cert); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("%s mode = %v, err %v; want 0644", cert, info, err)
	}
	reissueSwitchTestWantNoFile(t, cert+".new-"+reissueSwitchTestStamp)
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
			cert := e.certPath(deployercred.Identity(tc.id))
			tmp := cert + ".new-" + reissueSwitchTestStamp
			if err := os.WriteFile(tmp, []byte("stale"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := e.sw.Switch(t.Context(), deployercred.Identity(tc.id), e.newDir); err != nil {
				t.Fatalf("Switch(%s) = %v", tc.id, err)
			}
			reissueSwitchTestWantInstalled(t, cert, "new "+tc.id)
			reissueSwitchTestWantInstalled(t, cert+".before-"+reissueSwitchTestStamp, "old "+tc.id)
			link := filepath.Join(e.overseer, tc.link)
			if len(e.renames) != 2 || e.renames[0] != [2]string{tmp, cert} || e.renames[1] != [2]string{link + ".new-" + reissueSwitchTestStamp, link} {
				t.Fatalf("renames = %v; want certificate temp then unique link temp over %s", e.renames, link)
			}
			reissueSwitchTestWantLink(t, link, e.newDir)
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
	reissueSwitchTestWantInstalled(t, e.certPath(deployercred.IdentityApply), "new "+string(deployercred.IdentityApply))
	reissueSwitchTestWantInstalled(t, e.certPath(deployercred.IdentityApply)+".before-"+reissueSwitchTestStamp, "old "+string(deployercred.IdentityApply))
	for _, id := range []deployercred.Identity{deployercred.IdentityOps, deployercred.IdentityBirdRead} {
		reissueSwitchTestWantFile(t, filepath.Join(e.certs, deployerNamedCert(id)), "old "+string(id))
		reissueSwitchTestWantLink(t, filepath.Join(e.overseer, strings.TrimPrefix(string(id), "gt-")+"-current"), e.old)
	}
}
func TestTownDeployerReissueSwitchPolicyPublishesNoCertificate(t *testing.T) {
	t.Parallel()
	e := newReissueSwitchTestEnv(t)
	for _, id := range []deployercred.Identity{deployercred.IdentityApply, deployercred.IdentityOps, deployercred.IdentityBirdRead} {
		if err := os.Remove(filepath.Join(e.newDir, deployerNamedCert(id))); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(e.certPath(id)); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(e.newDir, deployerNamedKubeconfig(deployercred.IdentityPolicy)), "new kubeconfig")
	if err := e.sw.Switch(t.Context(), deployercred.IdentityPolicy, e.newDir); err != nil {
		t.Fatalf("Switch(policy) with no certificate in %s = %v", e.newDir, err)
	}
	reissueSwitchTestWantCalls(t, e.calls, reissueSwitchTestPolicyArgv(e))
	if entries, err := os.ReadDir(e.certs); err != nil || len(entries) != 0 {
		t.Fatalf("%s holds %d entries, err %v; want none after the policy switch", e.certs, len(entries), err)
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
			return reissueSwitchTestOpsFail(e, os.Symlink(e.newDir, link+".new-"+reissueSwitchTestStamp), true)
		}},
		{"certificate copy error prints way back", "gt-deployer-ops", "rm-new-ops", 0, func(e *reissueSwitchTestEnv) string {
			_, err := os.ReadFile(filepath.Join(e.newDir, deployerNamedCert(deployercred.IdentityOps)))
			return reissueSwitchTestOpsFail(e, err, false)
		}},
		{"rename fails keeps old link", "gt-deployer-ops", "deny-rename", 0, func(e *reissueSwitchTestEnv) string {
			return reissueSwitchTestOpsFail(e, os.ErrPermission, true)
		}},
		{"certificate write fails keeps old and backup", "gt-deployer-ops", "block-cert-temp", 0, func(e *reissueSwitchTestEnv) string {
			return reissueSwitchTestOpsFail(e, os.WriteFile(e.certPath(deployercred.IdentityOps)+".new-"+reissueSwitchTestStamp, nil, 0o644), true)
		}},
		{"certificate backup write fails", "gt-deployer-ops", "block-cert-backup", 0, func(e *reissueSwitchTestEnv) string {
			return reissueSwitchTestOpsFail(e, os.WriteFile(e.certPath(deployercred.IdentityOps)+".before-"+reissueSwitchTestStamp, nil, 0o644), false)
		}},
		{"unreadable current certificate fails", "gt-deployer-ops", "current-is-dir", 0, func(e *reissueSwitchTestEnv) string {
			_, err := os.ReadFile(e.certPath(deployercred.IdentityOps))
			return reissueSwitchTestOpsFail(e, err, false)
		}},
		{"certificate chmod fails keeps old and backup", "gt-deployer-ops", "deny-chmod", 0, func(e *reissueSwitchTestEnv) string { return reissueSwitchTestOpsFail(e, os.ErrPermission, true) }},
		{"certificate rename fails keeps old and backup", "gt-deployer-ops", "deny-cert-rename", 0, func(e *reissueSwitchTestEnv) string { return reissueSwitchTestOpsFail(e, os.ErrPermission, true) }},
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
		{"apply cert chmod fails names certificate backup", "gt-deployer-apply", "deny-chmod", 2, func(e *reissueSwitchTestEnv) string {
			name := deployerNamedCert(deployercred.IdentityApply)
			return fmt.Sprintf("gt-deployer-apply: switch failed: %v; the way back is %s, and restore %s from %s.before-%s", os.ErrPermission, reissueSwitchTestBackupPath(), name, name, reissueSwitchTestStamp)
		}},
		{"policy backup fails stops unchanged", "gt-deployer-policy", "fail-policy-backup", 1, func(*reissueSwitchTestEnv) string {
			return "gt-deployer-policy: back up the kubeconfig: " + os.ErrClosed.Error()
		}},
		{"policy copy error prints way back", "gt-deployer-policy", "fail-policy-copy", 2, func(*reissueSwitchTestEnv) string {
			return fmt.Sprintf("gt-deployer-policy: switch failed: %v; the way back is %s", os.ErrClosed, reissuePolicyKubeconfig+".before-"+reissueSwitchTestStamp)
		}},
		{"hook refuses", "gt-deployer-hook", "", 0, func(*reissueSwitchTestEnv) string {
			return "gt-deployer-hook is not a reissue identity"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newReissueSwitchTestEnv(t)
			switch tc.breakIt {
			case "unlink":
				os.Remove(filepath.Join(e.overseer, "deployer-ops-current"))
			case "occupy":
				writeFile(t, filepath.Join(e.overseer, "deployer-ops-current.new-"+reissueSwitchTestStamp), "taken")
			case "rm-new-ops":
				os.Remove(filepath.Join(e.newDir, deployerNamedCert(deployercred.IdentityOps)))
			case "rm-new-apply":
				os.Remove(filepath.Join(e.newDir, deployerNamedCert(deployercred.IdentityApply)))
			case "deny-rename":
				e.failRenameTo = filepath.Join(e.overseer, "deployer-ops-current")
			case "deny-cert-rename":
				e.failRenameTo = e.certPath(deployercred.IdentityOps)
			case "current-is-dir":
				cert := e.certPath(deployercred.IdentityOps)
				os.Remove(cert)
				mustMkdirAll(t, cert)
			case "block-cert-backup":
				mustMkdirAll(t, e.certPath(deployercred.IdentityOps)+".before-"+reissueSwitchTestStamp)
			case "block-cert-temp":
				tmp := e.certPath(deployercred.IdentityOps) + ".new-" + reissueSwitchTestStamp
				mustMkdirAll(t, tmp)
				writeFile(t, filepath.Join(tmp, "keep"), "x")
			case "deny-chmod":
				e.sw.chmod = func(string, os.FileMode) error { return os.ErrPermission }
			case "fail-backup":
				e.failAt = 0
			case "fail-copy":
				e.failAt = 1
			case "fail-policy-backup":
				e.failAt = 0
			case "fail-policy-copy":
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
			cert := e.certPath(deployercred.Identity(tc.id))
			switch tc.breakIt {
			case "fail-backup":
				reissueSwitchTestWantCalls(t, e.calls, reissueSwitchTestApplyArgv(e)[:1])
			case "fail-copy", "rm-new-apply":
				reissueSwitchTestWantCalls(t, e.calls, reissueSwitchTestApplyArgv(e))
			case "fail-policy-backup":
				reissueSwitchTestWantCalls(t, e.calls, reissueSwitchTestPolicyArgv(e)[:1])
			case "fail-policy-copy":
				reissueSwitchTestWantCalls(t, e.calls, reissueSwitchTestPolicyArgv(e))
			case "deny-rename":
				link := filepath.Join(e.overseer, "deployer-ops-current")
				if len(e.renames) != 2 || e.renames[1] != [2]string{link + ".new-" + reissueSwitchTestStamp, link} {
					t.Fatalf("rename called %v; want certificate then %s.new-%s over %s", e.renames, link, reissueSwitchTestStamp, link)
				}
				reissueSwitchTestWantNoFile(t, link+".new-"+reissueSwitchTestStamp)
			case "deny-cert-rename":
				if len(e.renames) != 1 || e.renames[0] != [2]string{cert + ".new-" + reissueSwitchTestStamp, cert} {
					t.Fatalf("rename called %v; want certificate temp over %s", e.renames, cert)
				}
			}
			switch tc.breakIt {
			case "block-cert-temp", "deny-chmod", "deny-cert-rename":
				reissueSwitchTestWantFile(t, cert, "old "+tc.id)
				reissueSwitchTestWantFile(t, cert+".before-"+reissueSwitchTestStamp, "old "+tc.id)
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
func TestTownDeployerReissueSwitchMissingCurrentCert(t *testing.T) {
	t.Parallel()
	e := newReissueSwitchTestEnv(t)
	os.Remove(e.certPath(deployercred.IdentityOps))
	if err := e.sw.Switch(t.Context(), deployercred.IdentityOps, e.newDir); err != nil {
		t.Fatalf("Switch(ops) with no current certificate = %v", err)
	}
	reissueSwitchTestWantInstalled(t, e.certPath(deployercred.IdentityOps), "new gt-deployer-ops")
	reissueSwitchTestWantNoFile(t, e.certPath(deployercred.IdentityOps)+".before-"+reissueSwitchTestStamp)
}
func TestTownDeployerReissueSwitchStaleNewLink(t *testing.T) {
	t.Parallel()
	e := newReissueSwitchTestEnv(t)
	writeFile(t, filepath.Join(e.overseer, "deployer-ops-current.new"), "stale")
	if err := e.sw.Switch(t.Context(), deployercred.IdentityOps, e.newDir); err != nil {
		t.Fatalf("Switch(ops) with a stale .new link = %v", err)
	}
	reissueSwitchTestWantLink(t, filepath.Join(e.overseer, "deployer-ops-current"), e.newDir)
}
func TestTownDeployerReissueSwitchLinkedApplyPublishesShared(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		failAt int
		want   func(*reissueSwitchTestEnv) string
	}{
		{"publish through the deployer account keeps the link", -1, nil},
		{"failed publish names the kubeconfig way back and keeps the link", 2, func(*reissueSwitchTestEnv) string {
			return fmt.Sprintf("gt-deployer-apply: switch failed: %v; the way back is %s", os.ErrClosed, reissueSwitchTestBackupPath())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newReissueSwitchTestEnv(t)
			target := filepath.Join(t.TempDir(), "gt-deployer-apply.crt")
			writeFile(t, target, "old apply")
			cert := e.certPath(deployercred.IdentityApply)
			if err := os.Remove(cert); err != nil {
				t.Fatal(err)
			}
			mustSymlink(t, target, cert)
			e.failAt = tc.failAt
			err := e.sw.Switch(t.Context(), deployercred.IdentityApply, e.newDir)
			if tc.want == nil && err != nil {
				t.Fatalf("Switch(apply) over a symlink = %v", err)
			}
			if tc.want != nil && (err == nil || err.Error() != tc.want(e)) {
				t.Fatalf("Switch(apply) over a symlink = %v; want error %q", err, tc.want(e))
			}
			reissueSwitchTestWantLink(t, cert, target)
			for _, r := range e.renames {
				if r[0] == cert || r[1] == cert {
					t.Fatalf("rename %v names the certificate path %s", r, cert)
				}
			}
			publish := []string{reissueSudo, "-u", "gt-deployer", reissueCp, "-p", filepath.Join(e.newDir, deployerNamedCert(deployercred.IdentityApply)), deployerSharedApplyCert}
			reissueSwitchTestWantCalls(t, e.calls, append(reissueSwitchTestApplyArgv(e), publish))
		})
	}
}
