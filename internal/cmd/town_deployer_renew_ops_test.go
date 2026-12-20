package cmd

import (
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

func TestTownDeployerRenewOps(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	notAfter := time.Date(2027, 1, 19, 0, 0, 0, 0, time.UTC)
	cert := newReissueCert(t, deployercred.IdentityOps, notAfter)
	for _, tc := range []struct {
		name                                            string
		renewedToday, statFail, denied, noLink, cluster bool // cluster: the cluster client runs
		wantErr                                         string
		wantCalls                                       []string
	}{
		{name: "a due renewal calls Renew over the current kubeconfig and never the break-glass fetcher", cluster: true, wantCalls: []string{"make", "write", "probe", "probe", "probe", "probe", "switch"}},
		{name: "a new directory that exists is refused with no cluster call", renewedToday: true, wantErr: "was renewed today"},
		{name: "a new directory read error is refused naming the error", statFail: true, wantErr: "invalid argument"},
		{name: "a denied request returns the denied error, never calls the switcher and removes its directory", denied: true, cluster: true, wantErr: "the signing request was denied or failed: Denied", wantCalls: []string{"make"}},
		{name: "a missing link directory is an error naming it", noLink: true, wantErr: "deployer-ops-current"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			overseer := filepath.Join(home, "gt/.runtime/overseer")
			link, newDir := filepath.Join(overseer, "deployer-ops-current"), filepath.Join(overseer, "deployer-ops-"+now.Format("0102"))
			fsys := newFakeDeployerFS(1000)
			var fs deployercred.FS = fsys
			if tc.statFail {
				fs = reissueStatFailFS{fsys}
			}
			if tc.renewedToday {
				fsys.entries[newDir] = deployerEntry{mode: os.ModeDir | 0o700, owner: 1000}
			}
			if !tc.noLink {
				fsys.entries[link] = deployerEntry{mode: os.ModeSymlink | 0o755, owner: 1000}
			}
			calls := 0
			run := func(cmd *exec.Cmd) error {
				calls++
				if cmd.Args[0] != runnerKubeClient || strings.Contains(strings.Join(cmd.Args, " "), "gt-control") {
					t.Fatalf("the break-glass fetcher ran %q", cmd.Args)
				}
				if len(cmd.Args) < 4 || !slices.Equal(cmd.Args[1:3], []string{"--kubeconfig", filepath.Join(link, deployerNamedKubeconfig(deployercred.IdentityOps))}) || slices.Contains(cmd.Args, "approve") {
					t.Errorf("kube ran %q; want the current ops kubeconfig, no approve", cmd.Args)
				}
				if args := strings.Join(cmd.Args, " "); tc.denied && strings.Contains(args, ".status.conditions") {
					_, _ = cmd.Stdout.Write([]byte("Denied"))
				} else if !tc.denied && slices.Contains(cmd.Args, "jsonpath={.status.certificate}") {
					_, _ = cmd.Stdout.Write(cert)
				}
				return nil
			}
			f := newReissueFake(t, deployercred.IdentityOps, "")
			build := func(h string, r func(*exec.Cmd) error, c func() (*user.User, error)) (reissueEnv, error) {
				env, err := opsRenewEnv(h, r, c)
				if err == nil {
					env.Maker, env.Writer, env.Probe, env.Switcher = f, f, f.Probe, f
					if ok, cerr := env.Confirm("reissue"); !ok || cerr != nil {
						t.Errorf("Confirm = %v, %v; want true without prompting", ok, cerr)
					}
				}
				return env, err
			}
			var removed []string
			removeAll := func(p string) error { removed = append(removed, p); return nil }
			got, err := opsRenewIn(t.Context(), func() (string, error) { return home, nil }, func() time.Time { return now }, fs, run, deployerUser("deployer", "1000"), build, removeAll)
			if (err != nil) != (tc.wantErr != "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("opsRenewIn = %v; want error containing %q", err, tc.wantErr)
			}
			var wantRemoved []string
			if tc.denied {
				wantRemoved = []string{newDir}
			}
			if !slices.Equal(f.calls, tc.wantCalls) || (err == nil && !got.Equal(notAfter)) || tc.cluster != (calls > 0) || !slices.Equal(removed, wantRemoved) {
				t.Errorf("calls %v, notAfter %v, cluster calls %d, removed %v; want %v, %v, cluster %v, removed %v", f.calls, got, calls, removed, tc.wantCalls, notAfter, tc.cluster, wantRemoved)
			}
		})
	}
	t.Run("home and login errors are returned", func(t *testing.T) {
		t.Parallel()
		_, err := opsRenewIn(t.Context(), func() (string, error) { return "", errors.New("no home") }, func() time.Time { return now }, newFakeDeployerFS(1000), nil, nil, nil, nil)
		_, err2 := opsRenewIn(t.Context(), func() (string, error) { return t.TempDir(), nil }, func() time.Time { return now }, newFakeDeployerFS(1000), nil, func() (*user.User, error) { return nil, errors.New("no login") }, opsRenewEnv, nil)
		if err == nil || !strings.Contains(err.Error(), "no home") || err2 == nil || !strings.Contains(err2.Error(), "no login") {
			t.Errorf("errors = %v, %v; want home and login errors", err, err2)
		}
	})
}
