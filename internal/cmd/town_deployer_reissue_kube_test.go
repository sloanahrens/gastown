package cmd

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// TestTownDeployerReissueKubeRunsClientThroughKubeconfigFirst: --kubeconfig comes first; args, stdin and stdout pass through.
func TestTownDeployerReissueKubeRunsClientThroughKubeconfigFirst(t *testing.T) {
	t.Parallel()
	var argv []string
	var stdin []byte
	out, err := breakGlassKube("/home/ops/.kube/break-glass", func(cmd *exec.Cmd) error {
		argv = cmd.Args
		stdin, _ = io.ReadAll(cmd.Stdin)             // a bytes.Reader cannot fail
		_, _ = io.WriteString(cmd.Stdout, "created") // nor a bytes.Buffer
		return nil
	})(t.Context(), []byte("manifest"), "create", "-f", "-")
	want := []string{runnerKubeClient, "--kubeconfig", "/home/ops/.kube/break-glass", "create", "-f", "-"}
	if err != nil || !slices.Equal(argv, want) || string(stdin) != "manifest" || string(out) != "created" {
		t.Errorf("err %v, argv %q, stdin %q, stdout %q; want nil, %q, manifest, created", err, argv, stdin, out, want)
	}
}

// TestTownDeployerReissueKubeRefusesPinnedFlags: each pinned flag, as --flag value, --flag=value or -s<value>, is refused with no run.
func TestTownDeployerReissueKubeRefusesPinnedFlags(t *testing.T) {
	t.Parallel()
	argvs := [][]string{{"-shttps://s3cret:6443"}}
	for _, flag := range []string{"--kubeconfig", "--context", "--server", "-s", "--user", "--cluster", "--token", "--as", "--as-group"} {
		argvs = append(argvs, []string{flag, "s3cret"}, []string{flag + "=s3cret"})
	}
	for _, argv := range argvs {
		t.Run(strings.Join(argv, " "), func(t *testing.T) {
			t.Parallel()
			ran := false
			run := func(*exec.Cmd) error { ran = true; return nil }
			_, kerr := breakGlassKube("/home/ops/.kube/break-glass", run)(t.Context(), nil, argv...)
			_, perr := newKubeconfigProbe(run)(t.Context(), "/home/ops/.kube/new", argv...)
			_, rerr := newReissueProbe(run)(t.Context(), reissueApplyKubeconfig, argv...)
			if kerr == nil || perr == nil || rerr == nil || ran {
				t.Errorf("kube error %v, probe error %v, reissue probe error %v, run %v; want all refused with no run", kerr, perr, rerr, ran)
			}
		})
	}
}

// TestTownDeployerReissueKubeProbeAnswers: the probe starts with the new path; exit 1 with stdout no is the answer, any other outcome is an error with no stdout.
func TestTownDeployerReissueKubeProbeAnswers(t *testing.T) {
	t.Parallel()
	// exit -1 is a child that cannot start; an empty want is an error row.
	for _, tc := range []struct {
		name, stdout string
		exit         int
		want         string
	}{
		{"exit 1 with no", "no", 1, "no"},
		{"exit 1 with no and a newline", "no\n", 1, "no\n"},
		{"exit 1 with yes", "yes", 1, ""},
		{"exit 2 with no", "no", 2, ""},
		{"exit 0 with yes", "yes", 0, "yes"},
		{"a child that cannot start", "", -1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var argv []string
			got, err := newKubeconfigProbe(func(cmd *exec.Cmd) error {
				argv = cmd.Args
				_, _ = io.WriteString(cmd.Stdout, tc.stdout)
				switch tc.exit {
				case 0:
					return nil
				case -1:
					return errors.New("exec: kubectl not found")
				}
				return exitStatusErr{code: tc.exit}
			})(t.Context(), "/home/ops/.kube/new", "auth", "can-i", "get", "secrets")
			want := []string{runnerKubeClient, "--kubeconfig", "/home/ops/.kube/new", "auth", "can-i", "get", "secrets"}
			if (err != nil) != (tc.want == "") || got != tc.want || !slices.Equal(argv, want) {
				t.Errorf("got (%q, %v), argv %q; want %q, error %t", got, err, argv, tc.want, tc.want == "")
			}
		})
	}
}

// TestTownDeployerReissueKubeReissueProbeRows: the reissue env's probe runs kubectl
// through sudo for the apply and policy kubeconfigs under the deployer home, directly
// for ops and bird-read, keeps exit 1 with stdout "no" as "no" through sudo, and takes
// the direct form for a sibling sharing the home string prefix or a path leaving it.
func TestTownDeployerReissueKubeReissueProbeRows(t *testing.T) {
	t.Parallel()
	const stamp, home = "1220", "/home/ops"
	apply := reissueDeployerHome + "/.gt/deployer-" + stamp + "/" + deployerNamedKubeconfig(deployercred.IdentityApply)
	policy := reissueDeployerHome + "/.gt/deployer-policy-" + stamp + "/" + deployerNamedKubeconfig(deployercred.IdentityPolicy)
	ops := filepath.Join(home, "gt/.runtime/overseer/deployer-ops-"+stamp, deployerNamedKubeconfig(deployercred.IdentityOps))
	bird := filepath.Join(home, "gt/.runtime/overseer/bird-read-"+stamp, deployerNamedKubeconfig(deployercred.IdentityBirdRead))
	sibling := reissueDeployerHome + "-other/x"
	leaving := reissueDeployerHome + "/../x"
	checks := []string{"auth", "can-i", "get", "secrets"}
	sudo := func(kubeconfig string) []string {
		return append([]string{"sudo", "-u", "gt-deployer", runnerKubeClient, "--kubeconfig", kubeconfig}, checks...)
	}
	direct := func(kubeconfig string) []string {
		return append([]string{runnerKubeClient, "--kubeconfig", kubeconfig}, checks...)
	}
	for _, tc := range []struct {
		name, kubeconfig, stdout string
		exit                     int
		want                     []string
		wantErr                  bool
	}{
		{"apply identity runs through sudo", apply, "", 0, sudo(apply), false},
		{"policy identity runs through sudo", policy, "", 0, sudo(policy), false},
		{"ops identity has no sudo", ops, "", 0, direct(ops), false},
		{"bird-read identity has no sudo", bird, "", 0, direct(bird), false},
		{"sudo exit 1 with stdout no is the answer no", policy, "no", 1, sudo(policy), false},
		{"sudo non-no exit is an error", policy, "", 2, sudo(policy), true},
		{"sibling sharing the home string prefix has no sudo", sibling, "", 0, direct(sibling), false},
		{"uncleaned path leaving the home has no sudo", leaving, "", 0, direct(leaving), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var argv []string
			var stdin []byte
			run := func(cmd *exec.Cmd) error {
				argv = cmd.Args
				stdin, _ = io.ReadAll(cmd.Stdin)
				_, _ = io.WriteString(cmd.Stdout, tc.stdout)
				if tc.exit != 0 {
					return exitStatusErr{code: tc.exit}
				}
				return nil
			}
			env, _, _, err := productionReissueEnvWith(t.TempDir(), run, func() (*user.User, error) {
				return &user.User{Username: "ops", HomeDir: home}, nil
			})
			if err != nil {
				t.Fatalf("env: %v", err)
			}
			got, err := env.Probe(t.Context(), tc.kubeconfig, checks...)
			if (err != nil) != tc.wantErr || got != tc.stdout || !slices.Equal(argv, tc.want) || len(stdin) != 0 {
				t.Errorf("got (%q, %v), argv %q, stdin %q; want %q, error %t, %q, empty", got, err, argv, stdin, tc.stdout, tc.wantErr, tc.want)
			}
		})
	}
}

// TestTownDeployerReissueKubeSharedProbePathUnderDeployerHomeHasNoSudo: newKubeconfigProbe,
// which the renew envs share, keeps its direct argv under the deployer home.
func TestTownDeployerReissueKubeSharedProbePathUnderDeployerHomeHasNoSudo(t *testing.T) {
	t.Parallel()
	kubeconfig := reissueApplyKubeconfig
	checks := []string{"auth", "can-i", "get", "secrets"}
	var argv []string
	got, err := newKubeconfigProbe(func(cmd *exec.Cmd) error {
		argv = cmd.Args
		_, _ = io.WriteString(cmd.Stdout, "yes")
		return nil
	})(t.Context(), kubeconfig, checks...)
	want := append([]string{runnerKubeClient, "--kubeconfig", kubeconfig}, checks...)
	if err != nil || got != "yes" || !slices.Equal(argv, want) {
		t.Errorf("got (%q, %v), argv %q; want yes, nil, %q", got, err, argv, want)
	}
}

// TestTownDeployerReissueKubeFailureNamesFirstStderrLine: a failing exit returns no stdout; its error names the exit and the scrubbed first stderr line only.
func TestTownDeployerReissueKubeFailureNamesFirstStderrLine(t *testing.T) {
	t.Parallel()
	out, err := breakGlassKube("/home/ops/.kube/break-glass", func(cmd *exec.Cmd) error {
		_, _ = io.WriteString(cmd.Stdout, "partial")
		_, _ = io.WriteString(cmd.Stderr, "forbidden token=abc123\nsecond line\n")
		return exitStatusErr{code: 3}
	})(t.Context(), nil, "get", "secrets")
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if out != nil || !strings.Contains(msg, "exited 3: forbidden") || strings.Contains(msg, "abc123") || strings.Contains(msg, "second line") || strings.Contains(msg, "partial") {
		t.Errorf("out %q, error %q; want no stdout and an error naming exit 3 and the scrubbed first line", out, msg)
	}
}

// TestTownDeployerReissueKubeRefusesRelativeKubeconfig: a relative kubeconfig is refused by refuseKubeconfigExec before any run, from each function.
func TestTownDeployerReissueKubeRefusesRelativeKubeconfig(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		call func(ctx context.Context, run func(*exec.Cmd) error) error
	}{
		{"break-glass", func(ctx context.Context, run func(*exec.Cmd) error) error {
			_, err := breakGlassKube("relative/break-glass", run)(ctx, nil, "get", "secrets")
			return err
		}},
		{"probe", func(ctx context.Context, run func(*exec.Cmd) error) error {
			_, err := newKubeconfigProbe(run)(ctx, "relative/new", "auth", "can-i", "get", "secrets")
			return err
		}},
		{"reissue probe", func(ctx context.Context, run func(*exec.Cmd) error) error {
			_, err := newReissueProbe(run)(ctx, "relative/new", "auth", "can-i", "get", "secrets")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ran := false
			err := tc.call(t.Context(), func(*exec.Cmd) error { ran = true; return nil })
			if err == nil || !strings.Contains(err.Error(), "not an absolute path") || ran {
				t.Errorf("error %v, run %v; want a refusal for the relative path with no run", err, ran)
			}
		})
	}
}

// TestTownDeployerReissueKubeCancelledContextIsNamed: a cancelled context is named as context canceled, with no stdout.
func TestTownDeployerReissueKubeCancelledContextIsNamed(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	out, err := breakGlassKube("/home/ops/.kube/break-glass", func(*exec.Cmd) error {
		return errors.New("signal: killed")
	})(ctx, nil, "get", "secrets")
	if out != nil || err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Errorf("out %q, error %v; want no stdout and an error naming context canceled", out, err)
	}
}
