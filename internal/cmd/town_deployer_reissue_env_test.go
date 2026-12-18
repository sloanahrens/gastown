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
			if fetch == nil || env.Probe == nil || env.Confirm == nil || env.MaxLifetime == nil || env.Issue == nil {
				t.Errorf("Fetcher=%v Probe=%v Confirm=%v MaxLifetime=%v Issue=%v; want all wired", fetch != nil, env.Probe != nil, env.Confirm != nil, env.MaxLifetime != nil, env.Issue != nil)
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
			if env.Kube != nil || env.Maker != nil || env.Writer != nil || env.Switcher != nil || readCA != nil {
				t.Errorf("Kube=%v Maker=%v Writer=%v Switcher=%v CA=%v; want nil until 7b/10 and 7c/10", env.Kube != nil, env.Maker != nil, env.Writer != nil, env.Switcher != nil, readCA != nil)
			}
		}},
	} {
		t.Run(tc.name, tc.check)
	}
}
