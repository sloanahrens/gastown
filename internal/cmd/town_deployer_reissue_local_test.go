package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/deployercred"
)

type statFailFS struct{ *fakeDeployerFS }

func (statFailFS) Lstat(string) (deployercred.Info, error) {
	return deployercred.Info{}, os.ErrInvalid
}
func TestTownDeployerReissueLocal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want, exp string
		id              deployercred.Identity
		days            int
		flags           string
	}{
		{"ops", "", "expirationSeconds: 2592000", deployercred.IdentityOps, 30, ""},
		{"bird-read", "", "expirationSeconds: 7776000", deployercred.IdentityBirdRead, 90, ""},
		{"days passed", "", "expirationSeconds: 1123200", deployercred.IdentityOps, 13, ""},
		{"existing directory", "must not exist", "", deployercred.IdentityOps, 30, "x"},
		{"directory read error", "must not exist: invalid argument", "", deployercred.IdentityOps, 30, "s"},
		{"days refused", "make the signing request", "", deployercred.IdentityOps, 0, ""},
		{"certificate refused", "write the kubeconfig", "", deployercred.IdentityOps, 30, "w"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fsys := newFakeDeployerFS(1000)
			l := reissueLocal{home: t.TempDir(), server: "https://127.0.0.1:64459", ca: deployerTestCertificate(t, "ca"), base: deployerEnv{asUser: "deployer", getenv: func(string) string { return "" }, current: deployerUser("deployer", "1000"), fs: fsys}}
			dir := filepath.Join(l.home, "gt/.runtime/overseer", strings.TrimPrefix(string(tc.id), "gt-")+"-stamp")
			if tc.flags == "s" {
				l.base.fs = statFailFS{fsys}
			} else if tc.flags == "x" {
				fsys.entries[dir] = deployerEntry{mode: os.ModeDir | 0o700, owner: 1000}
			}
			var csr []byte
			var err error
			if tc.flags == "w" {
				_, err = l.Write(t.Context(), tc.id, dir, []byte("junk"))
			} else if csr, dir, err = l.Make(t.Context(), tc.id, tc.days, "stamp"); err == nil && tc.want == "" {
				cert := deployerTestCertificate(t, string(tc.id))
				kubePath, werr := l.Write(t.Context(), tc.id, dir, cert)
				key, certPath := filepath.Join(dir, deployerNamedKey(tc.id)), filepath.Join(dir, deployerNamedCert(tc.id))
				if werr != nil || !strings.Contains(string(csr), tc.exp) || fsys.entries[dir].mode != os.ModeDir|0o700 || fsys.entries[key].mode != 0o600 || string(fsys.entries[certPath].data) != string(cert) || !strings.Contains(string(fsys.entries[kubePath].data), "https://127.0.0.1:64459") || !strings.Contains(string(fsys.entries[kubePath].data), certPath) {
					t.Errorf("write %v; dir %v key %v kube %s csr %s, want 0700, 0600, server and %s", werr, fsys.entries[dir].mode, fsys.entries[key].mode, fsys.entries[kubePath].data, csr, certPath)
				}
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("err = %v, want %q", err, tc.want)
			} else if tc.want == "" && err != nil {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
