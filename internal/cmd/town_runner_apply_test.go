package cmd

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/runnerroll"
)

// newTownRunnerApplyTestCmd is the apply's command with its flags bound, the kubeconfig set, and its output discarded.
func newTownRunnerApplyTestCmd(t *testing.T, kubeconfig string) *cobra.Command {
	t.Helper()
	c := &cobra.Command{}
	bindTownRunnerApplyFlags(c)
	c.SetOut(io.Discard)
	if err := c.Flags().Set("kubeconfig", kubeconfig); err != nil {
		t.Fatal(err)
	}
	return c
}

// testTownRunnerRunsSeam is a runs seam that names one rig and needs no viewer token.
func testTownRunnerRunsSeam() runnerRollRunsSeam {
	return runnerRollRunsSeam{
		client: func() (runnerroll.ForgejoRunLister, error) { return (*forgejo.Client)(nil), nil },
		repos:  func(string) ([]string, error) { return []string{"gastown/gastown"}, nil },
	}
}

// TestTownRunnerApplyRefusesInPod: inside a pod the apply refuses before it looks the town up, and no exec runs.
func TestTownRunnerApplyRefusesInPod(t *testing.T) {
	t.Parallel()
	looked := false
	run := func(*exec.Cmd) error {
		t.Error("the kubeconfig exec ran inside a pod")
		return nil
	}
	err := runTownRunnerApplyWith(newTownRunnerApplyTestCmd(t, "/home/ops/.kube/deployer"), nil,
		func() (string, error) { looked = true; return "/town", nil },
		func(string) string { return "1" }, run, testTownRunnerRunsSeam(), rand.Reader, wallRollClock{})
	if err == nil {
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
	const kubeconfig = "/home/ops/.kube/deployer"
	town := func() (string, error) { return "/town", nil }
	tests := []struct {
		name     string
		cmd      *cobra.Command
		findTown func() (string, error)
		runs     runnerRollRunsSeam
		cause    error // nil: any refusal
	}{
		{"no town", newTownRunnerApplyTestCmd(t, kubeconfig), func() (string, error) { return "", townErr }, testTownRunnerRunsSeam(), townErr},
		{"no runs read", newTownRunnerApplyTestCmd(t, kubeconfig), town, runnerRollRunsSeam{repos: func(string) ([]string, error) { return nil, reposErr }}, reposErr},
		{"flags unreadable", &cobra.Command{}, town, testTownRunnerRunsSeam(), nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ran := false
			run := func(*exec.Cmd) error {
				ran = true
				return nil
			}
			err := runTownRunnerApplyWith(tc.cmd, nil, tc.findTown, func(string) string { return "" }, run, tc.runs, rand.Reader, wallRollClock{})
			if err == nil || (tc.cause != nil && !errors.Is(err, tc.cause)) {
				t.Fatalf("the apply returned %v, want a refusal wrapping %v", err, tc.cause)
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
		runs: testTownRunnerRunsSeam(),
		out:  io.Discard,
	}
	deps, err := townRunnerApplyDeps("/town", env, wallRollClock{})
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

// TestTownRunnerApplyWithRunsThroughTheKubeconfigExec: runTownRunnerApplyWith, given a recording run, makes the
// hold store's first read through the kubeconfig exec, so the command it starts begins kubectl --kubeconfig <path>.
// The run fails every read, so the apply stops at the first one and starts no wait. If runTownRunnerApplyWith fell
// back to productionPodExec, run would never be called and no argv would be recorded.
func TestTownRunnerApplyWithRunsThroughTheKubeconfigExec(t *testing.T) {
	t.Parallel()
	const kubeconfig = "/home/ops/.kube/deployer"
	var argvs [][]string
	run := func(cmd *exec.Cmd) error {
		argvs = append(argvs, cmd.Args)
		return errors.New("the recording run fails every read")
	}
	err := runTownRunnerApplyWith(newTownRunnerApplyTestCmd(t, kubeconfig), nil,
		func() (string, error) { return t.TempDir(), nil },
		func(string) string { return "" }, run, testTownRunnerRunsSeam(), rand.Reader, wallRollClock{})
	if err == nil {
		t.Fatal("the apply went on past a read that failed")
	}
	if len(argvs) == 0 {
		t.Fatalf("the kubeconfig exec ran no command, so the hold store's first read did not go through it (the apply returned %v)", err)
	}
	want := []string{runnerKubeClient, "--kubeconfig", kubeconfig}
	if len(argvs[0]) < len(want) || !slices.Equal(argvs[0][:len(want)], want) {
		t.Errorf("first started argv = %q, want it to begin %q", argvs[0], want)
	}
}

// TestTownRunnerApplyRequestEnvUsesItsClockAndRandom: the request env reads its now from the clock and its random
// from the reader it is given, so a fixed clock and known bytes come back out of it. A builder that kept time.Now or
// rand.Reader would return the wall time and random bytes and fail a check. No process starts and nothing sleeps.
func TestTownRunnerApplyRequestEnvUsesItsClockAndRandom(t *testing.T) {
	t.Parallel()
	fixed := time.Date(2026, 12, 18, 10, 5, 0, 0, time.UTC)
	known := []byte{0x0a, 0x0b, 0x0c, 0x0d, 0x0e}
	env := townRunnerApplyRequestEnv(&rollClock{now: fixed}, bytes.NewReader(known))
	if got := env.now(); !got.Equal(fixed) {
		t.Errorf("env.now() = %v, want the clock's %v", got, fixed)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(env.random, buf); err != nil {
		t.Fatalf("reading 4 bytes from env.random: %v", err)
	}
	if !bytes.Equal(buf, known[:4]) {
		t.Errorf("env.random read %x, want the reader's first 4 bytes %x", buf, known[:4])
	}
}
