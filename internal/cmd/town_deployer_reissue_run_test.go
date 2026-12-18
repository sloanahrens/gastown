package cmd

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// runFake is every seam of a break-glass run; it records the calls in order and clusterCA's path.
type runFake struct {
	t               *testing.T
	failID          deployercred.Identity
	fetchErr, caErr error
	made            deployercred.Identity
	calls           []string
	path            string
}

func runNotAfter() time.Time { return time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC) }

// reissueRunDir is a fresh 0700 break-glass directory under t.TempDir().
func reissueRunDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "dir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func (f *runFake) env() reissueEnv {
	return reissueEnv{Maker: f, Writer: f, Probe: f.Probe, Switcher: f, MaxLifetime: deployercred.MaxLifetime, Issue: f.Issue}
}
func (f *runFake) Fetch(context.Context) ([]byte, error) { return []byte("admin"), f.fetchErr }
func (f *runFake) ClusterCA(path string) ([]byte, error) {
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
func assertRemoved(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat %s = %v, want it removed", path, err)
	}
}

// TestTownDeployerReissueRunIdentities: the identities reissue in order after one clusterCA call with the fetched file's path, and the file is removed.
func TestTownDeployerReissueRunIdentities(t *testing.T) {
	t.Parallel()
	f := &runFake{t: t}
	ids := []deployercred.Identity{deployercred.IdentityOps, deployercred.IdentityBirdRead, deployercred.IdentityApply}
	dir := reissueRunDir(t)
	results, err := runReissue(t.Context(), f.env(), f.Fetch, f.ClusterCA, dir, ids, "stamp")
	if err != nil {
		t.Fatalf("runReissue = %v", err)
	}
	wantCalls := []string{"clusterCA", "make gt-deployer-ops", "switch gt-deployer-ops", "make gt-bird-read", "switch gt-bird-read", "make gt-deployer-apply", "switch gt-deployer-apply"}
	wantPath := filepath.Join(dir, "gt-control.kubeconfig")
	if !slices.Equal(f.calls, wantCalls) || f.path != wantPath || len(results) != len(ids) {
		t.Errorf("calls = %v, clusterCA at %s; want %v, at %s; %d results, want %d", f.calls, f.path, wantCalls, wantPath, len(results), len(ids))
	}
	for i, r := range results {
		if r.id != ids[i] || !r.notAfter.Equal(runNotAfter()) {
			t.Errorf("result %d = %+v", i, r)
		}
	}
	assertRemoved(t, f.path)
}

// TestTownDeployerReissueRunFailures: a Fetch, clusterCA or identity failure stops the run with that error, leaves zero not-afters where skipped, and closes the file on every exit.
func TestTownDeployerReissueRunFailures(t *testing.T) {
	t.Parallel()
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
			dir := reissueRunDir(t)
			ids := []deployercred.Identity{deployercred.IdentityOps, deployercred.IdentityBirdRead, deployercred.IdentityApply}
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
				// Fetch returned no file: the fake records no Close call and nothing remains.
				if len(f.calls) != 0 || f.path != "" {
					t.Errorf("calls = %v, clusterCA path = %q; want none after a Fetch failure", f.calls, f.path)
				}
			} else if f.path != wantPath {
				t.Errorf("clusterCA path = %s, want %s", f.path, wantPath)
			}
			assertRemoved(t, wantPath)
		})
	}
}

// TestTownDeployerReissueRunCloseError: a Close error is joined to the run's error and the identities keep their not-afters.
func TestTownDeployerReissueRunCloseError(t *testing.T) {
	t.Parallel()
	f := &runFake{t: t}
	dir := reissueRunDir(t)
	path := filepath.Join(dir, "gt-control.kubeconfig")
	// Replacing the credential with a non-empty directory makes Close fail to remove it.
	swapForDir := func(got string) ([]byte, error) {
		if got != path {
			t.Errorf("clusterCA path = %s, want %s", got, path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			return nil, err
		}
		return []byte("ca"), os.WriteFile(filepath.Join(path, "held"), nil, 0o600)
	}
	results, err := runReissue(t.Context(), f.env(), f.Fetch, swapForDir, dir, []deployercred.Identity{deployercred.IdentityApply}, "stamp")
	want := "removing the break-glass credential " + path + ": removeat gt-control.kubeconfig: " + syscall.ENOTEMPTY.Error()
	if !errors.Is(err, syscall.ENOTEMPTY) || err.Error() != want {
		t.Errorf("runReissue error = %v, want %q joining ENOTEMPTY", err, want)
	}
	if len(results) != 1 || !results[0].notAfter.Equal(runNotAfter()) {
		t.Errorf("results = %+v, want apply reissued", results)
	}
}
