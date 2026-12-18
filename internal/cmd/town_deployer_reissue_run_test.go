package cmd

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// runFake is every seam of a break-glass run over all identities. It records the
// clusterCA, make and switch calls in order and clusterCA's path and call count.
type runFake struct {
	t        *testing.T
	failID   deployercred.Identity
	fetchErr error
	caErr    error
	made     deployercred.Identity
	calls    []string
	caCalls  int
	path     string
}

func runNotAfter() time.Time { return time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC) }

func (f *runFake) env() reissueEnv {
	return reissueEnv{Maker: f, Writer: f, Probe: f.Probe, Switcher: f, MaxLifetime: deployercred.MaxLifetime, Issue: f.Issue}
}

func (f *runFake) Fetch(context.Context) ([]byte, error) { return []byte("admin"), f.fetchErr }

func (f *runFake) ClusterCA(path string) ([]byte, error) {
	f.caCalls++
	f.path = path
	f.calls = append(f.calls, "clusterCA")
	return []byte("ca"), f.caErr
}

func (f *runFake) Make(_ context.Context, id deployercred.Identity, _ int, _ string) ([]byte, string, error) {
	f.calls = append(f.calls, "make "+string(id))
	f.made = id
	if id == f.failID {
		return nil, "", errors.New("run fake: make failed")
	}
	return []byte("csr"), "new/" + string(id), nil
}

func (f *runFake) Issue(_ context.Context, _ deployerreissue.Kube, _ deployerreissue.Confirm, id deployercred.Identity, _ []byte) ([]byte, error) {
	return base64.StdEncoding.DecodeString(string(newReissueCert(f.t, id, runNotAfter())))
}

func (f *runFake) Write(context.Context, deployercred.Identity, string, []byte) (string, error) {
	return "kubeconfig", nil
}

func (f *runFake) Probe(_ context.Context, _ string, args ...string) (string, error) {
	return reissueProofAnswers(f.made)[strings.Join(args, " ")], nil
}

func (f *runFake) Switch(_ context.Context, id deployercred.Identity, _ string) error {
	f.calls = append(f.calls, "switch "+string(id))
	return nil
}

// assertRemoved fails t unless the break-glass file at path is gone.
func assertRemoved(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat %s = %v, want it removed", path, err)
	}
}

// TestTownDeployerReissueRunIdentities: ops, bird-read and apply reissue in order
// after clusterCA is called once with the fetched file's path, each not-after is
// returned, and the file is removed.
func TestTownDeployerReissueRunIdentities(t *testing.T) {
	t.Parallel()
	f := &runFake{t: t}
	ids := []deployercred.Identity{deployercred.IdentityOps, deployercred.IdentityBirdRead, deployercred.IdentityApply}
	dir := t.TempDir()
	results, err := runReissue(t.Context(), f.env(), f.Fetch, f.ClusterCA, dir, ids, "stamp")
	if err != nil {
		t.Fatalf("runReissue = %v", err)
	}
	wantCalls := []string{"clusterCA", "make gt-deployer-ops", "switch gt-deployer-ops", "make gt-bird-read", "switch gt-bird-read", "make gt-deployer-apply", "switch gt-deployer-apply"}
	wantPath := filepath.Join(dir, "gt-control.kubeconfig")
	if !slices.Equal(f.calls, wantCalls) || f.caCalls != 1 || f.path != wantPath {
		t.Errorf("calls = %v, clusterCA %d at %s; want %v, once at %s", f.calls, f.caCalls, f.path, wantCalls, wantPath)
	}
	for i, r := range results {
		if r.id != ids[i] || !r.notAfter.Equal(runNotAfter()) {
			t.Errorf("result %d = %+v", i, r)
		}
	}
	assertRemoved(t, f.path)
}

// TestTownDeployerReissueRunFailures: a Fetch failure, a clusterCA failure and a
// failing identity each stop the run with that error; the results hold a zero
// not-after for the identities not reached, and the file is closed on every exit.
func TestTownDeployerReissueRunFailures(t *testing.T) {
	t.Parallel()
	ids := []deployercred.Identity{deployercred.IdentityOps, deployercred.IdentityBirdRead, deployercred.IdentityApply}
	beforeApply := []string{"make gt-deployer-ops", "switch gt-deployer-ops", "make gt-bird-read", "switch gt-bird-read", "make gt-deployer-apply"}
	for _, tc := range []struct {
		name            string
		fetchErr, caErr error
		failID          deployercred.Identity
		want            string
		calls           []string
		reached         int
	}{
		{"fetch", errors.New("run fake: fetch failed"), nil, "", "fetching the break-glass credential failed", nil, 0},
		{"cluster CA", nil, errors.New("run fake: no CA"), "", "read the cluster CA: run fake: no CA", []string{"clusterCA"}, 0},
		{"identity", nil, nil, deployercred.IdentityApply, "reissue gt-deployer-apply: make: run fake: make failed", append([]string{"clusterCA"}, beforeApply...), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &runFake{t: t, fetchErr: tc.fetchErr, caErr: tc.caErr, failID: tc.failID}
			dir := t.TempDir()
			results, err := runReissue(t.Context(), f.env(), f.Fetch, f.ClusterCA, dir, ids, "stamp")
			if err == nil || err.Error() != tc.want || !slices.Equal(f.calls, tc.calls) {
				t.Errorf("runReissue = %v, calls %v; want error %q, calls %v", err, f.calls, tc.want, tc.calls)
			}
			for i, r := range results {
				if reissued := !r.notAfter.IsZero(); reissued != (i < tc.reached) {
					t.Errorf("result %d reissued = %v, want %v", i, reissued, i < tc.reached)
				}
			}
			wantPath := filepath.Join(dir, "gt-control.kubeconfig")
			if tc.fetchErr != nil {
				// Fetch returned no file, so there is no Close to call: the fake
				// records no clusterCA or identity call and no credential remains.
				if f.caCalls != 0 || f.path != "" {
					t.Errorf("clusterCA calls = %d, path = %q; want none", f.caCalls, f.path)
				}
				assertRemoved(t, wantPath)
				return
			}
			if f.caCalls != 1 || f.path != wantPath {
				t.Errorf("clusterCA calls = %d, path = %s; want once at %s", f.caCalls, f.path, wantPath)
			}
			assertRemoved(t, f.path)
		})
	}
}

// TestTownDeployerReissueRunCloseError: when Close cannot remove the file, its
// error is joined to the run's error, and the identities still report their not-afters.
func TestTownDeployerReissueRunCloseError(t *testing.T) {
	t.Parallel()
	f := &runFake{t: t}
	// root.Remove refuses a directory that is not empty, so Close fails.
	swapForDir := func(path string) ([]byte, error) {
		if err := os.Remove(path); err != nil {
			return nil, err
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			return nil, err
		}
		return []byte("ca"), os.WriteFile(filepath.Join(path, "held"), nil, 0o600)
	}
	ids := []deployercred.Identity{deployercred.IdentityApply}
	results, err := runReissue(t.Context(), f.env(), f.Fetch, swapForDir, t.TempDir(), ids, "stamp")
	if err == nil || !strings.HasPrefix(err.Error(), "removing the break-glass credential ") {
		t.Errorf("runReissue error = %v, want the removal error", err)
	}
	if len(results) != 1 || !results[0].notAfter.Equal(runNotAfter()) {
		t.Errorf("results = %+v, want apply reissued", results)
	}
}
