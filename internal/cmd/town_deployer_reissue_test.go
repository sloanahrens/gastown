package cmd

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// env returns f as every seam of one reissue, with Confirm answering yes and
// MaxLifetime and Issue the production ones.
func (f *reissueFake) env() reissueEnv {
	return reissueEnv{
		Maker: f, Kube: f.Kube, Confirm: func(string) (bool, error) { return true, nil },
		Writer: f, Probe: f.Probe, Switcher: f, MaxLifetime: deployercred.MaxLifetime,
		Issue: deployerreissue.Issue, CA: []byte("ca"), Server: "https://cluster.example",
	}
}

// reissueOne reissues id over a fake that fails at the fail step.
func reissueOne(t *testing.T, id deployercred.Identity, fail string) (*reissueFake, time.Time, error) {
	t.Helper()
	f := newReissueFake(t, id, fail)
	notAfter, err := reissueIdentity(t.Context(), f.env(), id, "stamp")
	return f, notAfter, err
}

// TestTownDeployerReissueIdentities: each identity makes its request at its
// maximum lifetime, issues, writes, parses the not-after, proves and switches
// in that order, and returns its certificate's not-after.
func TestTownDeployerReissueIdentities(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id   deployercred.Identity
		days int
	}{
		{deployercred.IdentityBirdRead, 90},
		{deployercred.IdentityApply, 30},
		{deployercred.IdentityOps, 30},
	} {
		t.Run(string(tc.id), func(t *testing.T) {
			t.Parallel()
			f, notAfter, err := reissueOne(t, tc.id, "")
			if err != nil {
				t.Fatalf("reissueIdentity = %v", err)
			}
			wantCalls := []string{"make", "kube", "kube", "kube", "kube", "write", "probe", "probe", "probe", "probe", "switch"}
			if !slices.Equal(f.calls, wantCalls) {
				t.Errorf("calls = %v, want %v", f.calls, wantCalls)
			}
			if !slices.Equal(f.days, []int{tc.days}) {
				t.Errorf("days = %v, want [%d]", f.days, tc.days)
			}
			if !notAfter.Equal(time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)) {
				t.Errorf("notAfter = %v, want 2027-03-01T00:00:00Z", notAfter)
			}
		})
	}
}

// TestTownDeployerReissueLifetimeWhole: a lifetime that is not a positive whole
// number of days, or cannot be read, is refused before make runs.
func TestTownDeployerReissueLifetimeWhole(t *testing.T) {
	t.Parallel()
	const id = deployercred.IdentityApply
	errLifetime := errors.New("no lifetime")
	for _, tc := range []struct {
		name     string
		lifetime time.Duration
		err      error
		want     string
	}{
		{"not whole days", 36 * time.Hour, nil, "reissue gt-deployer-apply: the lifetime 36h0m0s is not a whole number of days"},
		{"zero", 0, nil, "reissue gt-deployer-apply: the lifetime 0s is not a whole number of days"},
		{"negative", -24 * time.Hour, nil, "reissue gt-deployer-apply: the lifetime -24h0m0s is not a whole number of days"},
		{"read error", 0, errLifetime, "reissue gt-deployer-apply: lifetime: no lifetime"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newReissueFake(t, id, "")
			env := f.env()
			env.MaxLifetime = func(deployercred.Identity) (time.Duration, error) {
				return tc.lifetime, tc.err
			}
			_, err := reissueIdentity(t.Context(), env, id, "stamp")
			if err == nil || err.Error() != tc.want {
				t.Errorf("reissueIdentity error = %v, want %q", err, tc.want)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Errorf("reissueIdentity error = %v, want wrapping %v", err, tc.err)
			}
			if len(f.calls) != 0 {
				t.Errorf("calls = %v, want none because make never ran", f.calls)
			}
		})
	}
}

// TestTownDeployerReissueStepFailures: a failure at make, issue, write or the
// switch returns an error naming the identity and the step, and the recorded
// calls stop where the failed step ran.
func TestTownDeployerReissueStepFailures(t *testing.T) {
	t.Parallel()
	const id = deployercred.IdentityApply
	for _, tc := range []struct {
		fail  string
		want  string
		calls []string
	}{
		{"make", "reissue gt-deployer-apply: make: reissue fake: make failed", []string{"make"}},
		{"issue", "reissue gt-deployer-apply: issue: delete csr gt-deployer-apply: reissue fake: issue failed", []string{"make", "kube"}},
		{"write", "reissue gt-deployer-apply: write: reissue fake: write failed", []string{"make", "kube", "kube", "kube", "kube", "write"}},
		{"reissue", "reissue gt-deployer-apply: reissue: prove gt-deployer-apply: auth whoami -o jsonpath={.status.userInfo.username} does not answer gt-deployer-apply", []string{"make", "kube", "kube", "kube", "kube", "write", "probe"}},
	} {
		t.Run(tc.fail, func(t *testing.T) {
			t.Parallel()
			f, _, err := reissueOne(t, id, tc.fail)
			if err == nil || err.Error() != tc.want {
				t.Errorf("reissueIdentity error = %v, want %q", err, tc.want)
			}
			if !slices.Equal(f.calls, tc.calls) {
				t.Errorf("calls = %v, want %v", f.calls, tc.calls)
			}
		})
	}
}

// TestTownDeployerReissueNotAfter: a certificate that is not PEM is refused at
// the not-after step, so neither the proof nor the switch runs.
func TestTownDeployerReissueNotAfter(t *testing.T) {
	t.Parallel()
	const id = deployercred.IdentityApply
	f := newReissueFake(t, id, "")
	env := f.env()
	env.Issue = func(context.Context, deployerreissue.Kube, deployerreissue.Confirm, deployercred.Identity, []byte) ([]byte, error) {
		return []byte("not pem"), nil
	}
	_, err := reissueIdentity(t.Context(), env, id, "stamp")
	const want = "reissue gt-deployer-apply: not-after: the certificate is not PEM"
	if err == nil || err.Error() != want {
		t.Errorf("reissueIdentity error = %v, want %q", err, want)
	}
	wantCalls := []string{"make", "write"}
	if !slices.Equal(f.calls, wantCalls) {
		t.Errorf("calls = %v, want %v", f.calls, wantCalls)
	}
}

// TestTownDeployerReissueCertNotAfter: certNotAfter refuses bytes that are not
// PEM and a PEM CERTIFICATE block holding junk, and returns a good certificate's
// not-after.
func TestTownDeployerReissueCertNotAfter(t *testing.T) {
	t.Parallel()
	notAfter := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	goodPEM, err := base64.StdEncoding.DecodeString(string(newReissueCert(t, deployercred.IdentityApply, notAfter)))
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	for _, tc := range []struct {
		name    string
		certPEM []byte
		want    string
	}{
		{"not PEM", []byte("not pem"), "the certificate is not PEM"},
		{"junk block", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("junk")}), "parse the certificate:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := certNotAfter(tc.certPEM)
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Errorf("certNotAfter error = %v, want prefix %q", err, tc.want)
			}
		})
	}
	t.Run("good certificate", func(t *testing.T) {
		t.Parallel()
		got, err := certNotAfter(goodPEM)
		if err != nil {
			t.Fatalf("certNotAfter = %v", err)
		}
		if !got.Equal(notAfter) {
			t.Errorf("notAfter = %v, want %v", got, notAfter)
		}
	})
}
