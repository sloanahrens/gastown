package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

func TestTownDeployerReissueEnv(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "break-glass")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	env, fetch, readCA, err := productionReissueEnv(dir)
	for _, tc := range []struct {
		name  string
		check func(*testing.T)
	}{
		{"seams non-nil", func(t *testing.T) {
			t.Parallel()
			if fetch == nil || env.Kube == nil || env.Probe == nil || env.Confirm != nil || env.MaxLifetime == nil || env.Issue == nil || readCA == nil || env.Maker == nil || env.Writer == nil || env.Switcher == nil {
				t.Errorf("Fetcher=%v Kube=%v Probe=%v Confirm=%v MaxLifetime=%v Issue=%v CA=%v Maker=%v Writer=%v Switcher=%v; want all wired and Confirm unset", fetch != nil, env.Kube != nil, env.Probe != nil, env.Confirm != nil, env.MaxLifetime != nil, env.Issue != nil, readCA != nil, env.Maker != nil, env.Writer != nil, env.Switcher != nil)
			}
		}},
		{"production functions", func(t *testing.T) {
			t.Parallel()
			id := deployercred.IdentityOps
			lt, ltErr := env.MaxLifetime(id)
			wantLt, wantLtErr := deployercred.MaxLifetime(id)
			cert, issueErr := env.Issue(t.Context(), nil, nil, id, []byte("not a csr"))
			wantCert, wantIssueErr := deployerreissue.Issue(t.Context(), nil, nil, id, []byte("not a csr"))
			if lt != wantLt || fmt.Sprint(ltErr) != fmt.Sprint(wantLtErr) || string(cert) != string(wantCert) || fmt.Sprint(issueErr) != fmt.Sprint(wantIssueErr) {
				t.Errorf("MaxLifetime=%v,%v Issue=%q,%v; want %v,%v %q,%v", lt, ltErr, cert, issueErr, wantLt, wantLtErr, wantCert, wantIssueErr)
			}
		}},
		{"nil error", func(t *testing.T) {
			t.Parallel()
			if err != nil {
				t.Errorf("error = %v; want nil", err)
			}
		}},
		{"no login refuses", func(t *testing.T) {
			t.Parallel()
			noLogin := func() (*user.User, error) { return nil, errors.New("no login") }
			refused, _, _, err := productionReissueEnvWith(dir, nil, noLogin)
			if err == nil || refused.Maker != nil || refused.Writer != nil {
				t.Errorf("error = %v, Maker=%v; want a refusal reading the login with no Maker", err, refused.Maker != nil)
			}
		}},
		{"dispatch", func(t *testing.T) {
			t.Parallel()
			sub := t.TempDir()
			run, calls := fakeDeployerRun("")
			withRun, _, _, _ := productionReissueEnvWith(sub, run, user.Current)
			for _, tc := range []struct {
				id   deployercred.Identity
				days int
			}{
				{deployercred.IdentityApply, 30},
				{deployercred.IdentityPolicy, 1},
			} {
				prior := len(*calls)
				if _, _, err := withRun.Maker.Make(t.Context(), tc.id, tc.days, "1218"); err != nil {
					t.Fatalf("%s Make: %v", tc.id, err)
				}
				if len(*calls) == prior {
					t.Errorf("%s Make ran no command; want the sudo form", tc.id)
				}
				for _, argv := range (*calls)[prior:] {
					if argv[0] != reissueSudo {
						t.Errorf("%s ran %q; want the sudo form", tc.id, argv)
					}
				}
			}
			before := len(*calls)
			for _, id := range []deployercred.Identity{deployercred.IdentityOps, deployercred.IdentityBirdRead} {
				if _, _, err := withRun.Maker.Make(t.Context(), id, 30, ".."); !strings.Contains(fmt.Sprint(err), "is not a path component") {
					t.Errorf("%s Make = %v; want the in-process refusal", id, err)
				}
				if _, err := withRun.Writer.Write(t.Context(), id, filepath.Join(sub, "new"), []byte("cert")); !strings.Contains(fmt.Sprint(err), "read the cluster CA") {
					t.Errorf("%s Write = %v; want a refusal reading the CA", id, err)
				}
			}
			if _, err := withRun.Writer.Write(t.Context(), deployercred.IdentityApply, filepath.Join(sub, "new"), []byte("cert")); !strings.Contains(fmt.Sprint(err), "read the cluster CA") {
				t.Errorf("apply Write = %v; want a refusal reading the CA before placement", err)
			}
			if len(*calls) != before {
				t.Errorf("ops and bird-read ran %d commands; want none", len(*calls)-before)
			}
			if err := os.WriteFile(filepath.Join(sub, deployerreissue.BreakGlassFileName), []byte("clusters:\n- name: prod\n  cluster:\n    certificate-authority-data: Q0E=\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			d, ok := withRun.Writer.(reissueDispatch)
			if !ok || d.apply.server != forwardedServer || d.apply.caParent != "/Users/Shared" {
				t.Fatalf("Writer = %T; want the apply pair with the forwarded server and /Users/Shared", withRun.Writer)
			}
			if ca, err := d.readCA(); err != nil || string(ca) != "CA" {
				t.Errorf("readCA = %q, %v; want the CA of <dir>/gt-control.kubeconfig (CA)", ca, err)
			}
			d.apply.caParent = t.TempDir()
			d.local.base.getenv = func(string) string { return "" }
			prior := len(*calls)
			kubeconfig, err := d.Write(t.Context(), deployercred.IdentityPolicy, filepath.Join(sub, "new"), []byte("cert"))
			if err != nil || kubeconfig != filepath.Join(sub, "new", deployerNamedKubeconfig(deployercred.IdentityPolicy)) {
				t.Fatalf("policy Write = %q, %v; want the policy kubeconfig from the apply pair", kubeconfig, err)
			}
			if len(*calls) != prior+1 || (*calls)[prior][0] != reissueSudo || !strings.Contains(fmt.Sprint((*calls)[prior]), string(deployercred.IdentityPolicy)) {
				t.Errorf("policy Write ran %q; want one sudo command for gt-deployer-policy", (*calls)[prior:])
			}
			prior = len(*calls)
			if _, err := d.Write(t.Context(), deployercred.IdentityOps, filepath.Join(sub, "new"), []byte("cert")); !strings.Contains(fmt.Sprint(err), "holds no CERTIFICATE PEM block") || len(*calls) != prior {
				t.Errorf("ops Write = %v, runs %d; want the in-process refusal and no command", err, len(*calls)-prior)
			}
		}},
		{"kube over the break-glass file", func(t *testing.T) {
			t.Parallel()
			run, calls := fakeDeployerRun("")
			withRun, _, _, _ := productionReissueEnvWith(dir, run, user.Current)
			if deployerreissue.BreakGlassFileName != "gt-control.kubeconfig" || env.Kube == nil || withRun.Kube == nil {
				t.Fatalf("BreakGlassFileName=%q env.Kube=%v run.Kube=%v; want gt-control.kubeconfig and wired", deployerreissue.BreakGlassFileName, env.Kube != nil, withRun.Kube != nil)
			}
			if _, err := withRun.Kube(t.Context(), nil, "get", "secrets"); err != nil {
				t.Fatalf("Kube: %v", err)
			}
			want := []string{runnerKubeClient, "--kubeconfig", filepath.Join(dir, "gt-control.kubeconfig"), "get", "secrets"}
			if len(*calls) != 1 || fmt.Sprint((*calls)[0]) != fmt.Sprint(want) {
				t.Errorf("Kube ran %q; want %q", *calls, want)
			}
		}},
		{"cluster CA reader", func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "kubeconfig")
			if err := os.WriteFile(path, []byte("clusters:\n- name: prod\n  cluster:\n    certificate-authority-data: Q0E=\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			got, gotErr := readCA(path)
			want, wantErr := readClusterCA(path)
			if string(got) != string(want) || string(got) != "CA" || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
				t.Errorf("readCA = %q, %v; want readClusterCA's %q, %v (CA)", got, gotErr, want, wantErr)
			}
		}},
	} {
		t.Run(tc.name, tc.check)
	}
}
