package cmd

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/runnerroll"
)

// TestTownRunnerApplyRefusesInPod: inside a pod the apply refuses before it looks the town up, and no exec runs.
func TestTownRunnerApplyRefusesInPod(t *testing.T) {
	t.Parallel()
	looked := false
	env := townRunnerApplyEnv{
		getenv:   func(string) string { return "1" },
		findTown: func() (string, error) { looked = true; return "/town", nil },
		exec: func(context.Context, []string, []byte) ([]byte, int, error) {
			t.Error("the pod exec ran inside a pod")
			return nil, 0, nil
		},
	}
	if err := runTownRunnerApplyWith(env); err == nil {
		t.Fatal("the apply ran inside a pod")
	}
	if looked {
		t.Error("the apply looked the town up before it refused the pod")
	}
}

// TestTownRunnerApplyRefusesBeforeTheHold: a town that cannot be found, or runs that cannot be read, refuses with
// its cause before any exec runs, so no hold is taken.
func TestTownRunnerApplyRefusesBeforeTheHold(t *testing.T) {
	t.Parallel()
	townErr := errors.New("no town here")
	reposErr := errors.New("the rig registry cannot be read")
	tests := []struct {
		name     string
		findTown func() (string, error)
		repos    func(string) ([]string, error)
		cause    error
	}{
		{"no town", func() (string, error) { return "", townErr }, nil, townErr},
		{"no runs read", func() (string, error) { return "/town", nil }, func(string) ([]string, error) { return nil, reposErr }, reposErr},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ran := false
			env := townRunnerApplyEnv{
				getenv:   func(string) string { return "" },
				findTown: tc.findTown,
				exec: func(context.Context, []string, []byte) ([]byte, int, error) {
					ran = true
					return nil, 0, nil
				},
				runs: runnerRollRunsSeam{repos: tc.repos},
				out:  io.Discard,
			}
			err := runTownRunnerApplyWith(env)
			if !errors.Is(err, tc.cause) {
				t.Fatalf("the apply returned %v, want it to wrap %v", err, tc.cause)
			}
			if ran {
				t.Error("an exec ran before the refusal, so a hold could be taken")
			}
		})
	}
}

// TestTownRunnerApplyReadsThroughKubeconfig: the hold store and the landing read run through the kubeconfig exec,
// so each argv they build starts kubectl --kubeconfig <path>. A command that used productionPodExec would start
// kubectl with no kubeconfig and fail this row.
func TestTownRunnerApplyReadsThroughKubeconfig(t *testing.T) {
	t.Parallel()
	const kubeconfig = "/home/ops/.kube/deployer"
	var argvs [][]string
	run := func(cmd *exec.Cmd) error {
		argvs = append(argvs, cmd.Args)
		reply := "absent\n"
		if slices.Contains(cmd.Args, "cat") {
			reply = `{"at":"2026-12-18T00:00:00Z","landing_passes":0}`
		}
		_, err := io.WriteString(cmd.Stdout, reply)
		return err
	}
	env := townRunnerApplyEnv{
		exec: kubeconfigPodExecWith(kubeconfig, run),
		runs: runnerRollRunsSeam{
			client: func() (runnerroll.ForgejoRunLister, error) { return (*forgejo.Client)(nil), nil },
			repos:  func(string) ([]string, error) { return []string{"gastown/gastown"}, nil },
		},
		out: io.Discard,
	}
	deps, err := townRunnerApplyDeps("/town", env)
	if err != nil {
		t.Fatalf("the apply's deps cannot be built: %v", err)
	}
	if _, _, err := deps.Store.Read(t.Context()); err != nil {
		t.Fatalf("reading the hold through the kubeconfig exec: %v", err)
	}
	if _, _, _, err := deps.Landing(t.Context()); err != nil {
		t.Fatalf("reading the town health through the kubeconfig exec: %v", err)
	}
	want := []string{runnerKubeClient, "--kubeconfig", kubeconfig}
	if len(argvs) != 2 {
		t.Fatalf("the reads started %d commands, want 2", len(argvs))
	}
	for _, args := range argvs {
		if len(args) < len(want) || !slices.Equal(args[:len(want)], want) {
			t.Errorf("started argv = %q, want it to begin %q", args, want)
		}
	}
}
