package cmd

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/runnerroll"
	"github.com/steveyegge/gastown/internal/workspace"
)

// townRunnerApplyFlags holds the apply's flags, which init binds.
var townRunnerApplyFlags struct {
	plan, inbox, answers, kubeconfig string
	landingWait, runsWait, applyWait time.Duration
}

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
	f := townRunnerApplyCmd.Flags()
	f.StringVar(&townRunnerApplyFlags.plan, "plan", "", "the plan directory name to apply (required)")
	f.StringVar(&townRunnerApplyFlags.inbox, "inbox", "", "the deployer's inbox directory the apply request goes into (required)")
	f.StringVar(&townRunnerApplyFlags.answers, "answers", "", "the deployer's answers directory the answer is read from (required)")
	f.StringVar(&townRunnerApplyFlags.kubeconfig, "kubeconfig", "", "the kubeconfig that takes and reads the landing hold (required)")
	f.DurationVar(&townRunnerApplyFlags.landingWait, "landing-wait", 10*time.Minute, "longest wait for the landing pass in flight to end")
	f.DurationVar(&townRunnerApplyFlags.runsWait, "runs-wait", 20*time.Minute, "longest wait for the gate and post-land runs to finish")
	f.DurationVar(&townRunnerApplyFlags.applyWait, "apply-wait", runnerApplyBound, "longest wait for the deployer's answer to the apply request")
	for _, name := range []string{"plan", "inbox", "answers", "kubeconfig"} {
		_ = townRunnerApplyCmd.MarkFlagRequired(name)
	}
}

// townRunnerApplyEnv is what the apply runs with: its flags, the pod check and the
// town lookup, the pod exec the hold runs through, and the seams its reads and writes use.
type townRunnerApplyEnv struct {
	plan, inbox, answers             string
	landingWait, runsWait, applyWait time.Duration
	findTown                         func() (string, error)
	getenv                           func(string) string
	exec                             podExec
	runs                             runnerRollRunsSeam
	request                          townDeployerRequestEnv
	read                             func(name string) ([]byte, error)
	out                              io.Writer
}

// runTownRunnerApplyCmd is what `gt town runner apply` runs, with the kubeconfig's pod exec.
func runTownRunnerApplyCmd(cmd *cobra.Command, _ []string) error {
	f := townRunnerApplyFlags
	return runTownRunnerApplyWith(townRunnerApplyEnv{
		plan:        f.plan,
		inbox:       f.inbox,
		answers:     f.answers,
		landingWait: f.landingWait,
		runsWait:    f.runsWait,
		applyWait:   f.applyWait,
		findTown:    workspace.FindFromCwdOrError,
		getenv:      os.Getenv,
		exec:        kubeconfigPodExec(f.kubeconfig),
		runs:        productionRunsSeam(),
		request:     townDeployerRequestEnv{now: time.Now, random: rand.Reader, marshal: json.Marshal, create: createRequestFile, chmod: os.Chmod, remove: os.Remove},
		read:        os.ReadFile,
		out:         cmd.OutOrStdout(),
	})
}

// runTownRunnerApplyWith runs the apply. It refuses in a pod before it looks the town
// up, builds the roll's deps through env.exec, and runs runnerroll.Run over the apply target.
func runTownRunnerApplyWith(env townRunnerApplyEnv) error {
	if env.getenv(podEnv) != "" {
		return fmt.Errorf("gt town runner apply refuses inside a pod, where %s is set: the deployer's inbox is a host directory", podEnv)
	}
	townRoot, err := env.findTown()
	if err != nil {
		return fmt.Errorf("finding the town root: %w", err)
	}
	deps, err := townRunnerApplyDeps(townRoot, env)
	if err != nil {
		return fmt.Errorf("the apply's deps cannot be built, so it takes no hold: %w", err)
	}
	ctx, stop := rollContextFrom(liveRollSignals)
	defer stop()
	target := runnerApplyTarget{plan: env.plan, inbox: env.inbox, answers: env.answers, request: env.request, read: env.read, clock: wallRollClock{}, bound: env.applyWait}
	opts := runnerroll.RollOptions{LandingWait: env.landingWait, RunsWait: env.runsWait, Step: townRunnerApplyStep(env)}
	return runnerroll.Run(ctx, deps, target, opts)
}

// townRunnerApplyDeps builds what runnerroll.Run reads and holds, as runnerRollDepsForValues
// builds the roll's: the store and the landing read run through env.exec, and the runs read
// lists the rig repos through env.runs. A store or read that cannot be built is the error.
func townRunnerApplyDeps(townRoot string, env townRunnerApplyEnv) (runnerroll.RollDeps, error) {
	store, storeErr := podHoldStore(townRoot, env.exec)
	runs, runsErr := runnerRollRunsRead(townRoot, env.runs)
	return runnerroll.RollDeps{
		Store:    store,
		HoldPath: filepath.Join(townRoot, runnerroll.LandingHoldName),
		Owner:    rollOwner,
		Reason:   runnerroll.RollPause,
		Landing:  podLandingRead(townRoot, newPodRunner(env.exec)),
		Runs:     runs,
		Clock:    wallRollClock{},
		Now:      time.Now,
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
