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
		name                                   string
		existing, statFail, denied, keepWriter bool
		wantErr                                string
		wantCalls                              []string
	}{
		{"a due renewal calls Renew over the current kubeconfig and never the break-glass fetcher", false, false, false, false, "", []string{"make", "write", "probe", "probe", "probe", "probe", "switch"}},
		{"a new directory that exists is refused with no cluster call", true, false, false, false, "was renewed today", nil},
		{"a new directory read error is refused naming the error", false, true, false, false, "invalid argument", nil},
		{"a denied request returns the denied error and the switcher is never called", false, false, true, false, "the signing request was denied or failed: Denied", []string{"make"}},
		{"a missing link directory is an error naming it", false, false, false, true, "deployer-ops-current", []string{"make"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			fsys := newFakeDeployerFS(1000)
			fs := map[bool]deployercred.FS{false: fsys, true: reissueStatFailFS{fsys}}[tc.statFail]
			if tc.existing {
				fsys.entries[filepath.Join(home, "gt/.runtime/overseer", "deployer-ops-"+now.Format("0102"))] = deployerEntry{mode: os.ModeDir | 0o700, owner: 1000}
			}
			calls := 0
			run := func(cmd *exec.Cmd) error {
				calls++
				if cmd.Args[0] != runnerKubeClient {
					t.Fatalf("the break-glass fetcher ran %q", cmd.Args)
				}
				if len(cmd.Args) < 4 || cmd.Args[1] != "--kubeconfig" || cmd.Args[2] != filepath.Join(home, "gt/.runtime/overseer", "deployer-ops-current", deployerNamedKubeconfig(deployercred.IdentityOps)) || slices.Contains(cmd.Args, "approve") || strings.Contains(strings.Join(cmd.Args, " "), "gt-control") {
					t.Errorf("kube ran %q; want kubectl over the current ops kubeconfig, no approve, no break-glass", cmd.Args)
				}
				if !tc.denied && slices.Contains(cmd.Args, "jsonpath={.status.certificate}") {
					_, _ = cmd.Stdout.Write(cert)
				} else if tc.denied && strings.Contains(strings.Join(cmd.Args, " "), ".status.conditions") {
					_, _ = cmd.Stdout.Write([]byte("Denied"))
				}
				return nil
			}
			f := newReissueFake(t, deployercred.IdentityOps, "")
			build := func(h string, r func(*exec.Cmd) error, c func() (*user.User, error)) (reissueEnv, error) {
				env, err := opsRenewEnv(h, r, c)
				if err == nil {
					env.Maker, env.Probe, env.Switcher = f, f.Probe, f
					if !tc.keepWriter {
						env.Writer = f
					}
					if ok, cerr := env.Confirm("reissue"); !ok || cerr != nil {
						t.Errorf("Confirm = %v, %v; want true without prompting", ok, cerr)
					}
				}
				return env, err
			}
			got, err := opsRenewIn(t.Context(), func() (string, error) { return home, nil }, func() time.Time { return now }, fs, run, deployerUser("deployer", "1000"), build)
			if (err != nil) != (tc.wantErr != "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("opsRenewIn = %v; want error containing %q", err, tc.wantErr)
			}
			if !slices.Equal(f.calls, tc.wantCalls) || (err == nil && !got.Equal(notAfter)) || (tc.existing || tc.statFail) != (calls == 0) {
				t.Errorf("calls = %v, notAfter = %v, cluster calls = %d; want %v, %v", f.calls, got, calls, tc.wantCalls, notAfter)
			}
		})
	}
	t.Run("home and login errors are returned", func(t *testing.T) {
		t.Parallel()
		_, err := opsRenewIn(t.Context(), func() (string, error) { return "", errors.New("no home") }, func() time.Time { return now }, newFakeDeployerFS(1000), nil, nil, nil)
		_, err2 := opsRenewIn(t.Context(), func() (string, error) { return t.TempDir(), nil }, func() time.Time { return now }, newFakeDeployerFS(1000), nil, func() (*user.User, error) { return nil, errors.New("no login") }, opsRenewEnv)
		if err == nil || !strings.Contains(err.Error(), "no home") || err2 == nil || !strings.Contains(err2.Error(), "no login") {
			t.Errorf("errors = %v, %v; want home and login errors", err, err2)
		}
	})
}
