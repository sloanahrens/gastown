package cmd

import (
	"fmt"
	"os"
	"path/filepath"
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
			if fetch == nil || env.Kube == nil || env.Probe == nil || env.Confirm == nil || env.MaxLifetime == nil || env.Issue == nil || readCA == nil {
				t.Errorf("Fetcher=%v Kube=%v Probe=%v Confirm=%v MaxLifetime=%v Issue=%v CA=%v; want all wired", fetch != nil, env.Kube != nil, env.Probe != nil, env.Confirm != nil, env.MaxLifetime != nil, env.Issue != nil, readCA != nil)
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
		{"not wired", func(t *testing.T) {
			t.Parallel()
			if err == nil || err.Error() != "not wired" {
				t.Errorf("error = %v; want not wired", err)
			}
			if env.Maker != nil || env.Writer != nil || env.Switcher != nil {
				t.Errorf("Maker=%v Writer=%v Switcher=%v; want nil until 7c/10", env.Maker != nil, env.Writer != nil, env.Switcher != nil)
			}
		}},
		{"kube over the break-glass file", func(t *testing.T) {
			t.Parallel()
			run, calls := fakeDeployerRun("")
			withRun, _, _, _ := productionReissueEnvWith(dir, run)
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
