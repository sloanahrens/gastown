package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/deployercred"
)

type reissueStatFailFS struct{ *fakeDeployerFS }

func (reissueStatFailFS) Lstat(string) (deployercred.Info, error) {
	return deployercred.Info{}, os.ErrInvalid
}
func TestTownDeployerReissueLocal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, exp string
		id        deployercred.Identity
		days      int
	}{
		{"ops", "expirationSeconds: 2592000", deployercred.IdentityOps, 30},
		{"bird-read", "expirationSeconds: 7776000", deployercred.IdentityBirdRead, 90},
		{"days passed", "expirationSeconds: 1123200", deployercred.IdentityOps, 13},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fsys := newFakeDeployerFS(1000)
			l := reissueLocal{home: t.TempDir(), server: "https://127.0.0.1:64459", ca: deployerTestCertificate(t, "ca"), base: deployerEnv{asUser: "deployer", getenv: func(string) string { return "" }, current: deployerUser("deployer", "1000"), fs: fsys}}
			csr, dir, err := l.Make(t.Context(), tc.id, tc.days, "stamp")
			if err != nil {
				t.Fatalf("Make = %v", err)
			}
			cert := deployerTestCertificate(t, string(tc.id))
			kubePath, err := l.Write(t.Context(), tc.id, dir, cert)
			if err != nil {
				t.Fatalf("Write = %v", err)
			}
			certPath := filepath.Join(dir, deployerNamedCert(tc.id))
			kube := string(fsys.entries[kubePath].data)
			for what, ok := range map[string]bool{
				"csr days":       strings.Contains(string(csr), tc.exp),
				"directory mode": fsys.entries[dir].mode == os.ModeDir|0o700,
				"key mode":       fsys.entries[filepath.Join(dir, deployerNamedKey(tc.id))].mode == 0o600,
				"kube server":    strings.Contains(kube, "https://127.0.0.1:64459"),
				"kube cert":      strings.Contains(kube, certPath),
			} {
				if !ok {
					t.Errorf("%s is not as expected", what)
				}
			}
		})
	}
}
func newReissueLocalRefusal(t *testing.T) (reissueLocal, *fakeDeployerFS, string) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatalf("make the home directory: %v", err)
	}
	fsys := newFakeDeployerFS(1000)
	return reissueLocal{home: home, server: "https://127.0.0.1:64459", ca: deployerTestCertificate(t, "ca"), base: deployerEnv{asUser: "deployer", getenv: func(string) string { return "" }, current: deployerUser("deployer", "1000"), fs: fsys}}, fsys, home
}
func TestTownDeployerReissueLocalRefusesOtherMake(t *testing.T) {
	t.Parallel()
	for _, id := range []deployercred.Identity{deployercred.IdentityApply, deployercred.IdentityPolicy, deployercred.IdentityHook} {
		t.Run(string(id), func(t *testing.T) {
			t.Parallel()
			l, fsys, home := newReissueLocalRefusal(t)
			_, _, err := l.Make(t.Context(), id, 30, "stamp")
			if want := string(id) + " is not an ops or bird-read identity"; err == nil || err.Error() != want {
				t.Errorf("Make err = %v, want %q", err, want)
			}
			if entries, err := os.ReadDir(home); len(fsys.entries) != 0 || err != nil || len(entries) != 0 {
				t.Errorf("fake filesystem holds %s; home holds %d entries (err %v), want none", fsys.paths(), len(entries), err)
			}
		})
	}
}
func TestTownDeployerReissueLocalRefusesOtherWrite(t *testing.T) {
	t.Parallel()
	for _, id := range []deployercred.Identity{deployercred.IdentityApply, deployercred.IdentityPolicy, deployercred.IdentityHook} {
		t.Run(string(id), func(t *testing.T) {
			t.Parallel()
			l, fsys, home := newReissueLocalRefusal(t)
			_, err := l.Write(t.Context(), id, filepath.Join(home, "new"), deployerTestCertificate(t, string(id)))
			if want := string(id) + " is not an ops or bird-read identity"; err == nil || err.Error() != want {
				t.Errorf("Write err = %v, want %q", err, want)
			}
			if _, ok := fsys.entries[filepath.Join(home, "new", deployerNamedKubeconfig(id))]; ok || len(fsys.entries) != 0 {
				t.Errorf("fake filesystem holds %s, want no kubeconfig and no entry", fsys.paths())
			}
		})
	}
}

func TestTownDeployerReissueLocalRefuses(t *testing.T) {
	t.Parallel()
	ops, junk := deployercred.IdentityOps, []byte("junk")
	for _, tc := range []struct {
		name, want string
		run        func(*testing.T, reissueLocal, *fakeDeployerFS) error
	}{
		{"Make refuses another running user", `runs as "someone"`, func(_ *testing.T, l reissueLocal, _ *fakeDeployerFS) error {
			l.base.current = deployerUser("someone", "1000")
			_, _, err := l.Make(t.Context(), ops, 30, "stamp")
			return err
		}},
		{"Write refuses another running user", `runs as "someone"`, func(_ *testing.T, l reissueLocal, _ *fakeDeployerFS) error {
			l.base.current = deployerUser("someone", "1000")
			_, err := l.Write(t.Context(), ops, filepath.Join(l.home, "new"), junk)
			return err
		}},
		{"stamp is not a path component", "not a path component", func(_ *testing.T, l reissueLocal, _ *fakeDeployerFS) error {
			_, _, err := l.Make(t.Context(), ops, 30, "../stamp")
			return err
		}},
		{"existing directory", "must not exist", func(_ *testing.T, l reissueLocal, fsys *fakeDeployerFS) error {
			fsys.entries[filepath.Join(l.home, "gt/.runtime/overseer/deployer-ops-stamp")] = deployerEntry{mode: os.ModeDir | 0o700, owner: 1000}
			_, _, err := l.Make(t.Context(), ops, 30, "stamp")
			return err
		}},
		{"directory read error", "must not exist: invalid argument", func(_ *testing.T, l reissueLocal, fsys *fakeDeployerFS) error {
			l.base.fs = reissueStatFailFS{fsys}
			_, _, err := l.Make(t.Context(), ops, 30, "stamp")
			return err
		}},
		{"days refused", "make the signing request", func(_ *testing.T, l reissueLocal, _ *fakeDeployerFS) error {
			_, _, err := l.Make(t.Context(), ops, 0, "stamp")
			return err
		}},
		{"certificate refused", "write the kubeconfig", func(_ *testing.T, l reissueLocal, _ *fakeDeployerFS) error {
			_, err := l.Write(t.Context(), ops, filepath.Join(l.home, "new"), junk)
			return err
		}},
		{"unknown read path", "not the cluster CA or the new certificate", func(_ *testing.T, _ reissueLocal, _ *fakeDeployerFS) error {
			_, err := reissueLocalRead("ca", nil, "cert", nil)("other")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fsys := newFakeDeployerFS(1000)
			l := reissueLocal{home: t.TempDir(), server: "https://127.0.0.1:64459", ca: deployerTestCertificate(t, "ca"), base: deployerEnv{asUser: "deployer", getenv: func(string) string { return "" }, current: deployerUser("deployer", "1000"), fs: fsys}}
			if err := tc.run(t, l, fsys); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}
