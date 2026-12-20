package cmd

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// applyRenewCert is the certificate the apply kubeconfig names, and applyRenewKube is that kubeconfig.
const applyRenewCert = "/srv/gt-deployer/gt-deployer-apply.crt"
const applyRenewKube = "users:\n- name: gt-deployer-apply\n  user:\n    client-certificate: " + applyRenewCert + "\n"

// applyRenewPEM is the PEM certificate the due check reads from the apply certificate file.
func applyRenewPEM(t *testing.T, notAfter time.Time) []byte {
	t.Helper()
	pemBytes, err := base64.StdEncoding.DecodeString(string(newReissueCert(t, deployercred.IdentityApply, notAfter)))
	if err != nil {
		t.Fatalf("decode the certificate: %v", err)
	}
	return pemBytes
}

func TestTownDeployerRenewApply(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 9, 12, 0, 0, time.UTC)
	clusterCert := newReissueCert(t, deployercred.IdentityApply, time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC))
	dueCert := applyRenewPEM(t, time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC))
	notDueCert := applyRenewPEM(t, time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC))
	type row struct {
		name, kube, login, wantOut, wantErr string
		cert                                []byte
		dirExists, denied, wantCluster      bool
		wantSwitch                          bool
	}
	for _, tc := range []row{
		{name: "a due renewal as the deployer account renews and prints the new notAfter", kube: applyRenewKube, login: reissueDeployerUser, cert: dueCert, wantOut: "renewed gt-deployer-apply until 2027-03-01\n", wantCluster: true, wantSwitch: true},
		{name: "a certificate not due prints the date and makes no call", kube: applyRenewKube, login: reissueDeployerUser, cert: notDueCert, wantOut: "gt-deployer-apply not due until 2027-03-01\n"},
		{name: "another login is refused with no cluster call", kube: applyRenewKube, login: "someone", cert: dueCert, wantErr: "renews only as the deployer account"},
		{name: "an existing directory is refused with no cluster call", kube: applyRenewKube, login: reissueDeployerUser, cert: dueCert, dirExists: true, wantErr: "must not exist"},
		{name: "a kubeconfig with no client-certificate is an error naming the file", kube: "users:\n- name: x\n  user: {}\n", login: reissueDeployerUser, cert: dueCert, wantErr: reissueApplyKubeconfig},
		{name: "a client-certificate that is not an absolute path is an error naming the file", kube: "users:\n- name: x\n  user:\n    client-certificate: gt-deployer-apply.crt\n", login: reissueDeployerUser, cert: dueCert, wantErr: reissueApplyKubeconfig},
		{name: "a kubeconfig that is not YAML is an error naming the file", kube: "users: [", login: reissueDeployerUser, cert: dueCert, wantErr: "parsing the gt-deployer-apply kubeconfig"},
		{name: "a missing kubeconfig is an error naming the file", login: reissueDeployerUser, cert: dueCert, wantErr: "reading the gt-deployer-apply kubeconfig"},
		{name: "a denied request leaves the switcher uncalled", kube: applyRenewKube, login: reissueDeployerUser, cert: dueCert, denied: true, wantErr: "the signing request was denied", wantCluster: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			fsys := newFakeDeployerFS(1000)
			f := newReissueFake(t, deployercred.IdentityApply, "")
			if tc.dirExists {
				fsys.entries[filepath.Join(home, ".gt", "deployer-"+now.Format("0102-1504"))] = deployerEntry{mode: os.ModeDir | 0o700, owner: 1000}
			}
			files := map[string][]byte{applyRenewCert: tc.cert}
			if tc.kube != "" {
				files[reissueApplyKubeconfig] = []byte(tc.kube)
			}
			clusterCalls := 0
			run := func(cmd *exec.Cmd) error {
				clusterCalls++
				args := strings.Join(cmd.Args, " ")
				if tc.denied && strings.Contains(args, ".status.conditions") {
					_, _ = cmd.Stdout.Write([]byte("Denied"))
				} else if !tc.denied && strings.Contains(args, "jsonpath={.status.certificate}") {
					_, _ = cmd.Stdout.Write(clusterCert)
				}
				return nil
			}
			// The production applyRenewEnv builds the env; the fake file layer and the
			// fake probe and switch replace only what must not touch the real disk or cluster.
			build := func(h string, r func(*exec.Cmd) error, c func() (*user.User, error)) (reissueEnv, error) {
				ca := deployerTestCertificate(t, "ca")
				env, err := applyRenewEnv(h, r, c, func() ([]byte, error) { return ca, nil })
				if err != nil {
					return reissueEnv{}, err
				}
				l := env.Maker.(renewApplyLocal)
				l.base.fs, l.base.getenv = fsys, func(string) string { return "" }
				l.base.readFile = func(string) ([]byte, error) { return nil, errors.New("unexpected read") }
				l.base.write = func(string, []byte, os.FileMode) error { return errors.New("unexpected write") }
				env.Maker, env.Writer, env.Probe, env.Switcher = l, l, f.Probe, f
				return env, nil
			}
			homeFn, nowFn := func() (string, error) { return home, nil }, func() time.Time { return now }
			var out strings.Builder
			env := townDeployerRenewEnv{identity: "apply", window: 480 * time.Hour, ifDue: true, getenv: func(string) string { return "" }, home: homeFn, now: nowFn, out: &out,
				allowed: townDeployerRenewAllowed(deployerUser(tc.login, "1000")),
				readFile: func(p string) ([]byte, error) {
					if b, ok := files[p]; ok {
						return b, nil
					}
					return nil, os.ErrNotExist
				},
				renew: func(ctx context.Context) (time.Time, error) {
					return applyRenewIn(ctx, homeFn, nowFn, run, deployerUser(tc.login, "1000"), build)
				}}
			err := runTownDeployerRenewIn(t.Context(), env)
			switched := slices.Contains(f.calls, "switch")
			if (err != nil) != (tc.wantErr != "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) || out.String() != tc.wantOut || (clusterCalls > 0) != tc.wantCluster || switched != tc.wantSwitch {
				t.Fatalf("err=%v out=%q cluster=%d switched=%v; want err containing %q, out %q, cluster %v, switched %v", err, out.String(), clusterCalls, switched, tc.wantErr, tc.wantOut, tc.wantCluster, tc.wantSwitch)
			}
		})
	}
	t.Run("a failing login returns the apply build error through the renew closure with no cluster call", func(t *testing.T) {
		t.Parallel()
		calls := 0
		renew := townDeployerRenewClosure("apply",
			func() (string, error) { return t.TempDir(), nil },
			func() time.Time { return now },
			func(*exec.Cmd) error { calls++; return nil },
			func() (*user.User, error) { return nil, errors.New("no login") },
			applyKubeconfigEnv)
		_, err := renew(t.Context())
		if err == nil || !strings.Contains(err.Error(), "no login") || calls != 0 {
			t.Fatalf("renew closure error = %v, cluster calls = %d; want a login error with no cluster call", err, calls)
		}
	})
}

func TestTownDeployerRenewOpsRefusesDeployer(t *testing.T) {
	t.Parallel()
	if err := opsRenewAllowed(deployerUser(reissueDeployerUser, "1000")); err == nil || !strings.Contains(err.Error(), "renews gt-deployer-apply only") {
		t.Errorf("ops as the deployer account: err = %v; want a refusal", err)
	}
	if err := opsRenewAllowed(deployerUser("robin", "1000")); err != nil {
		t.Errorf("ops as robin: err = %v; want nil", err)
	}
	if err := opsRenewAllowed(func() (*user.User, error) { return nil, errors.New("no login") }); err == nil || !strings.Contains(err.Error(), "no login") {
		t.Errorf("a login error: err = %v; want it returned", err)
	}
	if err := applyLoginAllowed(func() (*user.User, error) { return nil, errors.New("no login") }); err == nil || !strings.Contains(err.Error(), "no login") {
		t.Errorf("an apply login error: err = %v; want it returned", err)
	}
	if err := opsRenewAllowed(func() (*user.User, error) { return nil, nil }); err == nil {
		t.Error("ops with a nil login: want a refusal")
	}
	if err := applyLoginAllowed(func() (*user.User, error) { return nil, nil }); err == nil {
		t.Error("apply with a nil login: want a refusal")
	}
	if _, err := applyRenewIn(t.Context(), func() (string, error) { return "", errors.New("no home") }, time.Now, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "no home") {
		t.Errorf("a home error: err = %v; want it returned", err)
	}
}

func TestTownDeployerRenewApplyEnv(t *testing.T) {
	t.Parallel()
	var kubeArgs []string
	run := func(cmd *exec.Cmd) error { kubeArgs = cmd.Args; return nil }
	ca := deployerTestCertificate(t, "ca")
	env, err := applyRenewEnv(t.TempDir(), run, deployerUser(reissueDeployerUser, "1000"), func() ([]byte, error) { return ca, nil })
	if err != nil {
		t.Fatalf("applyRenewEnv: %v", err)
	}
	if _, err := env.Kube(t.Context(), nil, "get", "csr"); err != nil {
		t.Fatalf("Kube: %v", err)
	}
	sw, isSelf := env.Switcher.(*deployerSelfSwitcher)
	maker, isMaker := env.Maker.(renewApplyLocal)
	if !isSelf || sw.kubeconfig != reissueApplyKubeconfig || !isMaker || maker.base.asUser != reissueDeployerUser || !slices.Contains(kubeArgs, reissueApplyKubeconfig) {
		t.Errorf("switcher %T, maker %T, kube args %v; want the self switcher, the deployer-account maker and the apply kubeconfig", env.Switcher, env.Maker, kubeArgs)
	}
	if _, isWriter := env.Writer.(renewApplyLocal); !isWriter {
		t.Errorf("writer %T; want the deployer-account renewApplyLocal", env.Writer)
	}
	if reflect.ValueOf(env.Issue).Pointer() != reflect.ValueOf(deployerreissue.Renew).Pointer() {
		t.Error("Issue is not deployerreissue.Renew")
	}
	if ok, err := env.Confirm("gt-deployer-apply"); !ok || err != nil {
		t.Errorf("Confirm = %v, %v; want true and no error", ok, err)
	}
	if reflect.ValueOf(env.MaxLifetime).Pointer() != reflect.ValueOf(deployercred.MaxLifetime).Pointer() {
		t.Error("MaxLifetime is not deployercred.MaxLifetime")
	}
	if _, err := applyRenewEnv(t.TempDir(), run, deployerUser(reissueDeployerUser, "1000"), func() ([]byte, error) { return nil, errors.New("no CA") }); err == nil || !strings.Contains(err.Error(), "no CA") {
		t.Errorf("a CA error: err = %v; want it returned", err)
	}
}
