package cmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/deployerinbox"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/runnerroll"
)

// newTownRunnerApplyTestCmd is the apply's command with its flags bound, the kubeconfig set, a background context, and its output discarded.
func newTownRunnerApplyTestCmd(t *testing.T, kubeconfig string) *cobra.Command {
	t.Helper()
	c := &cobra.Command{}
	bindTownRunnerApplyFlags(c)
	c.SetContext(context.Background())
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

// idleRunLister lists no runs, so the runs read finds nothing in flight.
type idleRunLister struct{}

func (idleRunLister) ListRuns(context.Context, string, string, forgejo.RunFilter) (*forgejo.RunList, error) {
	return &forgejo.RunList{}, nil
}

// newRunnerApplyFixture runs the apply for one plan, with the deployer's answer set to answer, on a background
// context and a clock that starts at 2026-12-18 10:05 UTC. See newRunnerApplyFixtureWith.
func newRunnerApplyFixture(t *testing.T, answer string) ([]string, []string, error) {
	t.Helper()
	return newRunnerApplyFixtureWith(t, answer, &rollClock{now: time.Date(2026, 12, 18, 10, 5, 0, 0, time.UTC)}, context.Background())
}

// newRunnerApplyFixtureWith runs the apply for one plan on ctx, which is the command's context, with the deployer's
// answer set to answer; an empty answer writes no answer, so the wait for one runs until ctx or the bound ends. The
// apply's clock is clock. The pod is a fake that keeps the hold in memory and records its Create and Remove in order;
// its landing and runs reads report nothing in flight. It returns the events, the names of the request files in the
// inbox, and the apply's error.
func newRunnerApplyFixtureWith(t *testing.T, answer string, clock *rollClock, ctx context.Context) ([]string, []string, error) {
	t.Helper()
	town, inbox, answers := t.TempDir(), t.TempDir(), t.TempDir()
	now := clock.Now()
	random := []byte{0x0a, 0x0b, 0x0c, 0x0d}
	id, err := newRequestID(now, bytes.NewReader(random))
	if err != nil {
		t.Fatal(err)
	}
	if answer != "" {
		if err := os.WriteFile(filepath.Join(answers, id+".json"), []byte(fmt.Sprintf(`{"id":%q,"status":%q}`, id, answer)), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var events []string
	var content string // the hold file's text; "" while the hold is absent
	// run is called on the test goroutine, so t.Fatalf stops this test.
	run := func(cmd *exec.Cmd) error {
		argv := cmd.Args[slices.Index(cmd.Args, "--")+1:]
		script := strings.Join(argv, " ")
		var out string
		switch {
		case argv[0] == "rm":
			events, content = append(events, "Remove"), ""
		case argv[0] == "cat":
			paused := ""
			if content != "" {
				paused = runnerroll.RollPause
			}
			out = fmt.Sprintf(`{"at":%q,"landing_paused":%q,"landing_passes":0}`, now.Format(time.RFC3339), paused)
		case strings.Contains(script, "mktemp") && content == "":
			b, err := io.ReadAll(cmd.Stdin)
			if err != nil {
				t.Fatal(err)
			}
			events, content, out = append(events, "Create"), string(b), "created\n"
		case strings.Contains(script, "mktemp"):
			out = "exists\n"
		case strings.Contains(script, "echo absent") && content != "":
			out = "present\n" + content
		case strings.Contains(script, "echo absent"):
			out = "absent\n"
		default:
			t.Fatalf("the fake pod does not answer %q", argv)
		}
		_, err := io.WriteString(cmd.Stdout, out)
		return err
	}

	cmd := newTownRunnerApplyTestCmd(t, "/home/ops/.kube/deployer")
	cmd.SetContext(ctx)
	for name, v := range map[string]string{"plan": "2026-12-18-runner", "inbox": inbox, "answers": answers} {
		if err := cmd.Flags().Set(name, v); err != nil {
			t.Fatal(err)
		}
	}
	runs := runnerRollRunsSeam{
		client: func() (runnerroll.ForgejoRunLister, error) { return idleRunLister{}, nil },
		repos:  func(string) ([]string, error) { return []string{"gastown/gastown"}, nil },
	}
	err = runTownRunnerApplyWith(cmd, nil, func() (string, error) { return town, nil },
		func(string) string { return "" }, run, runs, bytes.NewReader(random), clock)
	entries, readErr := os.ReadDir(inbox)
	if readErr != nil {
		t.Fatal(readErr)
	}
	requests := make([]string, 0, len(entries))
	for _, e := range entries {
		requests = append(requests, e.Name())
	}
	return events, requests, err
}

// TestTownRunnerApplyFixtureRecordsTheHold: an applied run takes the hold and releases it, so the fake pod records
// Create then Remove. A run that records nothing leaves the events empty, and this row fails.
func TestTownRunnerApplyFixtureRecordsTheHold(t *testing.T) {
	t.Parallel()
	events, _, err := newRunnerApplyFixture(t, deployerinbox.StatusApplied)
	if err != nil {
		t.Fatalf("the applied run returned %v", err)
	}
	if want := []string{"Create", "Remove"}; !slices.Equal(events, want) {
		t.Errorf("the hold events = %q, want %q", events, want)
	}
}

// TestTownRunnerApplyApplied: an applied answer takes the hold, writes one apply request for the plan and releases
// the hold, with no error. A function that skips the release leaves the events without Remove, and this row fails.
func TestTownRunnerApplyApplied(t *testing.T) {
	t.Parallel()
	events, requests, err := newRunnerApplyFixture(t, deployerinbox.StatusApplied)
	if err != nil {
		t.Fatalf("the applied run returned %v", err)
	}
	if want := []string{"Create", "Remove"}; !slices.Equal(events, want) {
		t.Errorf("the hold events = %q, want %q (the release is the Remove)", events, want)
	}
	if len(requests) != 1 {
		t.Errorf("the inbox holds %d requests %q, want one apply request for the plan", len(requests), requests)
	}
}

// TestTownRunnerApplyFailed: a failed answer returns an error naming the status, and still releases the hold, so the
// fake pod records Create then Remove. A function that skips the release leaves the events without Remove, and this row fails.
func TestTownRunnerApplyFailed(t *testing.T) {
	t.Parallel()
	events, _, err := newRunnerApplyFixture(t, deployerinbox.StatusFailed)
	if err == nil || !strings.Contains(err.Error(), deployerinbox.StatusFailed) {
		t.Fatalf("the failed run returned %v, want an error naming the status %q", err, deployerinbox.StatusFailed)
	}
	if want := []string{"Create", "Remove"}; !slices.Equal(events, want) {
		t.Errorf("the hold events = %q, want %q (the release is the Remove)", events, want)
	}
}

// TestTownRunnerApplyRefused: a refused answer returns an error naming the status, and still releases the hold, so the
// fake pod records Create then Remove. A function that skips the release leaves the events without Remove, and this row fails.
func TestTownRunnerApplyRefused(t *testing.T) {
	t.Parallel()
	events, _, err := newRunnerApplyFixture(t, deployerinbox.StatusRefused)
	if err == nil || !strings.Contains(err.Error(), deployerinbox.StatusRefused) {
		t.Fatalf("the refused run returned %v, want an error naming the status %q", err, deployerinbox.StatusRefused)
	}
	if want := []string{"Create", "Remove"}; !slices.Equal(events, want) {
		t.Errorf("the hold events = %q, want %q (the release is the Remove)", events, want)
	}
}

// TestTownRunnerApplyCanceledAnswerWaitReleasesTheHold: a context canceled while the apply waits for the answer ends
// the run with the cancellation, releases the hold and writes at most one request. The clock's sleep cancels the
// command's context, so the wait sees it on its next check, and no answer is written. A run that ignores cmd.Context()
// waits out the bound and returns another error, and a function that skips the release leaves the events without
// Remove; each fails this row.
func TestTownRunnerApplyCanceledAnswerWaitReleasesTheHold(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clock := &rollClock{now: time.Date(2026, 12, 18, 10, 5, 0, 0, time.UTC), onSleep: cancel}
	events, requests, err := newRunnerApplyFixtureWith(t, "", clock, ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the canceled run returned %v, want the cancellation", err)
	}
	if want := []string{"Create", "Remove"}; !slices.Equal(events, want) {
		t.Errorf("the hold events = %q, want %q (the release is the Remove)", events, want)
	}
	if len(requests) > 1 {
		t.Errorf("the inbox holds %d requests %q, want at most one", len(requests), requests)
	}
}
