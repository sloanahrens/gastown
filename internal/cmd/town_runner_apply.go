package cmd

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/runnerroll"
	"github.com/steveyegge/gastown/internal/workspace"
)

var townRunnerApplyCmd = &cobra.Command{
	Use:   "apply",
	Short: "Apply one runner plan, holding landings around the apply",
	Long: `Take the landing hold through --kubeconfig, wait for the landing pass and the
gate and post-land runs to finish, write the deployer's apply request for --plan,
wait for its answer, and release the hold on every exit after it is taken.

A pod refuses: the deployer's inbox and answers are host directories.

Example:
  gt town runner apply --plan 2026-12-18-runner --inbox ~/gt/deployer/inbox --answers ~/gt/deployer/answers --kubeconfig ~/.kube/deployer`,
	Args: cobra.NoArgs,
	RunE: runTownRunnerApplyCmd,
}

func init() {
	townRunnerCmd.AddCommand(townRunnerApplyCmd)
	bindTownRunnerApplyFlags(townRunnerApplyCmd)
}

// bindTownRunnerApplyFlags declares the apply's flags on c, with the roll's waits as defaults.
func bindTownRunnerApplyFlags(c *cobra.Command) {
	f := c.Flags()
	f.String("plan", "", "the plan directory name to apply (required)")
	f.String("inbox", "", "the deployer's inbox directory the apply request goes into (required)")
	f.String("answers", "", "the deployer's answers directory the answer is read from (required)")
	f.String("kubeconfig", "", "the kubeconfig that takes and reads the landing hold (required)")
	f.Duration("landing-wait", 10*time.Minute, "longest wait for the landing pass in flight to end")
	f.Duration("runs-wait", 20*time.Minute, "longest wait for the gate and post-land runs to finish")
	f.Duration("apply-wait", runnerApplyBound, "longest wait for the deployer's answer to the apply request")
	for _, name := range []string{"plan", "inbox", "answers", "kubeconfig"} {
		_ = c.MarkFlagRequired(name)
	}
}

// townRunnerApplyEnv is what the apply runs with: its flags, the pod exec the hold runs through,
// and the seams its reads and writes use.
type townRunnerApplyEnv struct {
	plan, inbox, answers, kubeconfig string
	landingWait, runsWait, applyWait time.Duration
	exec                             podExec
	runs                             runnerRollRunsSeam
	request                          townDeployerRequestEnv
	read                             func(name string) ([]byte, error)
	out                              io.Writer
}

// readTownRunnerApplyEnv reads the apply's flags from c into an env. A flag that cannot be read is the error.
func readTownRunnerApplyEnv(c *cobra.Command) (townRunnerApplyEnv, error) {
	var errs []error
	str := func(name string) string {
		v, err := c.Flags().GetString(name)
		errs = append(errs, err)
		return v
	}
	dur := func(name string) time.Duration {
		v, err := c.Flags().GetDuration(name)
		errs = append(errs, err)
		return v
	}
	env := townRunnerApplyEnv{
		plan:        str("plan"),
		inbox:       str("inbox"),
		answers:     str("answers"),
		kubeconfig:  str("kubeconfig"),
		landingWait: dur("landing-wait"),
		runsWait:    dur("runs-wait"),
		applyWait:   dur("apply-wait"),
	}
	return env, errors.Join(errs...)
}

// runTownRunnerApplyCmd is what `gt town runner apply` runs, with the kubeconfig's pod exec and the production runs seam.
func runTownRunnerApplyCmd(cmd *cobra.Command, args []string) error {
	return runTownRunnerApplyWith(cmd, args, workspace.FindFromCwdOrError, os.Getenv, (*exec.Cmd).Run, productionRunsSeam(), rand.Reader, wallRollClock{})
}

// runTownRunnerApplyWith runs the apply. It refuses in a pod before it reads the flags or looks the
// town up, builds the exec over run and the roll's deps over that exec and runs, then runs
// runnerroll.Run over the apply target. The request id and the waits read random and clock.
func runTownRunnerApplyWith(cmd *cobra.Command, _ []string, findTown func() (string, error), getenv func(string) string, run func(*exec.Cmd) error, runs runnerRollRunsSeam, random io.Reader, clock runnerroll.Clock) error {
	if getenv(podEnv) != "" {
		return fmt.Errorf("gt town runner apply refuses inside a pod, where %s is set: the deployer's inbox is a host directory", podEnv)
	}
	env, err := readTownRunnerApplyEnv(cmd)
	if err != nil {
		return fmt.Errorf("reading the apply's flags: %w", err)
	}
	townRoot, err := findTown()
	if err != nil {
		return fmt.Errorf("finding the town root: %w", err)
	}
	env.exec = kubeconfigPodExecWith(env.kubeconfig, run)
	env.runs = runs
	env.request = townRunnerApplyRequestEnv(clock, random)
	env.read = os.ReadFile
	env.out = cmd.OutOrStdout()
	deps, err := townRunnerApplyDeps(townRoot, env, clock)
	if err != nil {
		return fmt.Errorf("the apply's deps cannot be built, so it takes no hold: %w", err)
	}
	signalCtx, stop := rollContextFrom(liveRollSignals)
	defer stop()
	// The run is a child of cmd.Context(), so a cancel of the command reaches it synchronously: the run
	// has ended before cancel returns, and a caller or test sees it at once. A signal is not a child of
	// the command, so it arrives through AfterFunc, which calls cancelRun in its own goroutine.
	ctx, cancelRun := context.WithCancel(cmd.Context())
	defer cancelRun()
	stopOnSignal := context.AfterFunc(signalCtx, cancelRun)
	defer stopOnSignal()
	target := runnerApplyTarget{plan: env.plan, inbox: env.inbox, answers: env.answers, request: env.request, read: env.read, clock: clock, bound: env.applyWait}
	opts := runnerroll.RollOptions{LandingWait: env.landingWait, RunsWait: env.runsWait, Step: townRunnerApplyStep(env)}
	return runnerroll.Run(ctx, deps, target, opts)
}

// townRunnerApplyRequestEnv is the request writer's seam for the apply: the request id reads its time
// from clock and its random suffix from random, and the file writes are createRequestFile and the os calls.
func townRunnerApplyRequestEnv(clock runnerroll.Clock, random io.Reader) townDeployerRequestEnv {
	return townDeployerRequestEnv{now: clock.Now, random: random, marshal: json.Marshal, create: createRequestFile, chmod: os.Chmod, remove: os.Remove}
}

// townRunnerApplyDeps builds what runnerroll.Run reads and holds, as runnerRollDepsForValues
// builds the roll's: the store and the landing read run through env.exec, and the runs read
// lists the rig repos through env.runs, and the roll waits on clock. A store or read that cannot
// be built is the error.
func townRunnerApplyDeps(townRoot string, env townRunnerApplyEnv, clock runnerroll.Clock) (runnerroll.RollDeps, error) {
	store, storeErr := podHoldStore(townRoot, env.exec)
	runs, runsErr := runnerRollRunsRead(townRoot, env.runs)
	return runnerroll.RollDeps{
		Store:    store,
		HoldPath: filepath.Join(townRoot, runnerroll.LandingHoldName),
		Owner:    rollOwner,
		Reason:   runnerroll.RollPause,
		Landing:  podLandingRead(townRoot, newPodRunner(env.exec)),
		Runs:     runs,
		Clock:    clock,
		Now:      clock.Now,
		TownRoot: townRoot,
		Out:      env.out,
	}, errors.Join(storeErr, runsErr)
}

// townRunnerApplyStep names step n of the apply, with the bound each wait has.
func townRunnerApplyStep(env townRunnerApplyEnv) func(int) string {
	return func(n int) string {
		switch n {
		case 1:
			return fmt.Sprintf("take the landing hold (owner %s, reason %q)", rollOwner, runnerroll.RollPause)
		case 2:
			return fmt.Sprintf("wait for the landing pass in flight to end (bound %s)", env.landingWait)
		case 3:
			return fmt.Sprintf("wait for the gate and post-land runs to finish (bound %s)", env.runsWait)
		case 4:
			return fmt.Sprintf("write the apply request for plan %s, then wait for its answer (bound %s)", env.plan, env.applyWait)
		}
		return "release the landing hold"
	}
}
