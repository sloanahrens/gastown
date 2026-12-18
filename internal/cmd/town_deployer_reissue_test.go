package cmd

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// env returns f as every seam of one reissue, with Confirm answering yes and
// MaxLifetime the production one.
func (f *reissueFake) env() reissueEnv {
	return reissueEnv{
		Maker: f, Kube: f.Kube, Confirm: func(string) (bool, error) { return true, nil },
		Writer: f, Probe: f.Probe, Switcher: f, MaxLifetime: deployercred.MaxLifetime,
		CA: []byte("ca"), Server: "https://cluster.example",
	}
}

// runReissue reissues id over a fake that fails at the fail step.
func runReissue(t *testing.T, id deployercred.Identity, fail string) (*reissueFake, time.Time, error) {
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
			f, notAfter, err := runReissue(t, tc.id, "")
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
