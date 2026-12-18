package cmd

import (
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// env returns f as every seam of one reissue, with Confirm answering yes.
func (f *reissueFake) env() reissueEnv {
	return reissueEnv{
		Maker: f, Kube: f.Kube, Confirm: func(string) (bool, error) { return true, nil },
		Writer: f, Probe: f.Probe, Switcher: f, CA: []byte("ca"), Server: "https://cluster.example",
	}
}

// runReissue reissues id over a fake that fails at the fail step.
func runReissue(t *testing.T, id deployercred.Identity, fail string) (*reissueFake, time.Time, error) {
	t.Helper()
	f := newReissueFake(t, id, fail)
	notAfter, err := reissueIdentity(t.Context(), f.env(), id, "stamp")
	return f, notAfter, err
}

// TestTownDeployerReissueIdentities: each identity makes, issues, writes,
// proves and switches in that order, and returns its certificate's not-after.
func TestTownDeployerReissueIdentities(t *testing.T) {
	t.Parallel()
	for _, id := range []deployercred.Identity{deployercred.IdentityBirdRead, deployercred.IdentityApply, deployercred.IdentityOps} {
		t.Run(string(id), func(t *testing.T) {
			t.Parallel()
			f, notAfter, err := runReissue(t, id, "")
			if err != nil {
				t.Fatalf("reissueIdentity = %v", err)
			}
			if got := slices.Compact(f.calls); !slices.Equal(got, []string{"make", "kube", "write", "probe", "switch"}) {
				t.Errorf("calls = %v, want make, kube, write, probe, switch", got)
			}
			if !notAfter.Equal(time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)) {
				t.Errorf("notAfter = %v, want 2027-03-01T00:00:00Z", notAfter)
			}
		})
	}
}
