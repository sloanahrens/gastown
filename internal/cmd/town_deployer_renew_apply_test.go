package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/deployercred"
)

func newRenewApplyLocal(t *testing.T) (renewApplyLocal, *fakeDeployerFS) {
	t.Helper()
	fsys := newFakeDeployerFS(1000)
	return renewApplyLocal{home: t.TempDir(), server: "https://127.0.0.1:64459", ca: deployerTestCertificate(t, "ca"), base: deployerEnv{asUser: reissueDeployerUser, getenv: func(string) string { return "" }, current: deployerUser(reissueDeployerUser, "1000"), fs: fsys}}, fsys
}

func TestRenewApplyLocal(t *testing.T) {
	t.Parallel()
	l, fsys := newRenewApplyLocal(t)
	csr, dir, err := l.Make(t.Context(), deployercred.IdentityApply, 30, "stamp")
	if err != nil || dir != filepath.Join(l.home, ".gt", "deployer-stamp") || fsys.entries[dir].mode != os.ModeDir|0o700 || !strings.Contains(string(csr), "expirationSeconds: 2592000") {
		t.Fatalf("Make = %s, %s, %v: want the 30-day request in a new 0700 directory", csr, dir, err)
	}
	kubePath, err := l.Write(t.Context(), deployercred.IdentityApply, dir, deployerTestCertificate(t, "apply"))
	if err != nil || kubePath != filepath.Join(dir, "gt-deployer-apply.kubeconfig") {
		t.Fatalf("Write = %s, %v", kubePath, err)
	}
	if kube := string(fsys.entries[kubePath].data); !strings.Contains(kube, "https://127.0.0.1:64459") || !strings.Contains(kube, filepath.Join(dir, "gt-deployer-apply.crt")) {
		t.Errorf("kubeconfig = %s, want the server and the new certificate", kube)
	}
}

func TestRenewApplyLocalRefusesOtherIdentity(t *testing.T) {
	t.Parallel()
	for _, id := range []deployercred.Identity{deployercred.IdentityOps, deployercred.IdentityPolicy, deployercred.IdentityBirdRead, deployercred.IdentityHook} {
		t.Run(string(id), func(t *testing.T) {
			t.Parallel()
			l, fsys := newRenewApplyLocal(t)
			_, _, mkErr := l.Make(t.Context(), id, 30, "stamp")
			_, wrErr := l.Write(t.Context(), id, filepath.Join(l.home, "new"), deployerTestCertificate(t, string(id)))
			if want := string(id) + " is not the apply identity"; mkErr == nil || mkErr.Error() != want || wrErr == nil || wrErr.Error() != want || len(fsys.entries) != 0 {
				t.Errorf("Make = %v, Write = %v, want %q from both and no entry", mkErr, wrErr, want)
			}
		})
	}
}

func TestRenewApplyLocalRefuses(t *testing.T) {
	t.Parallel()
	apply, junk := deployercred.IdentityApply, []byte("junk")
	for _, tc := range []struct {
		name, want string
		run        func(renewApplyLocal, *fakeDeployerFS) error
	}{
		{"another login", `runs as "someone"`, func(l renewApplyLocal, _ *fakeDeployerFS) error {
			l.base.current = deployerUser("someone", "1000")
			_, _, err := l.Make(t.Context(), apply, 30, "stamp")
			return err
		}},
		{"another --as-user", `--as-user is "deployer"`, func(l renewApplyLocal, _ *fakeDeployerFS) error {
			l.base.asUser = "deployer"
			_, _, err := l.Make(t.Context(), apply, 30, "stamp")
			return err
		}},
		{"stamp with a slash", "not a path component", func(l renewApplyLocal, _ *fakeDeployerFS) error {
			_, _, err := l.Make(t.Context(), apply, 30, "a/stamp")
			return err
		}},
		{"existing directory", "must not exist", func(l renewApplyLocal, fsys *fakeDeployerFS) error {
			fsys.entries[filepath.Join(l.home, ".gt", "deployer-stamp")] = deployerEntry{mode: os.ModeDir | 0o700, owner: 1000}
			_, _, err := l.Make(t.Context(), apply, 30, "stamp")
			return err
		}},
		{"directory read error", "must not exist: invalid argument", func(l renewApplyLocal, fsys *fakeDeployerFS) error {
			l.base.fs = reissueStatFailFS{fsys}
			_, _, err := l.Make(t.Context(), apply, 30, "stamp")
			return err
		}},
		{"signing request fails", "gt-deployer-apply: make the signing request", func(l renewApplyLocal, _ *fakeDeployerFS) error {
			_, _, err := l.Make(t.Context(), apply, 0, "stamp")
			return err
		}},
		{"kubeconfig fails", "gt-deployer-apply: write the kubeconfig", func(l renewApplyLocal, _ *fakeDeployerFS) error {
			_, err := l.Write(t.Context(), apply, filepath.Join(l.home, "new"), junk)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l, fsys := newRenewApplyLocal(t)
			if err := tc.run(l, fsys); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
			for p := range fsys.entries {
				if strings.HasSuffix(p, ".key") {
					t.Errorf("refused call wrote a key at %s", p)
				}
			}
		})
	}
}
