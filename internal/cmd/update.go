package cmd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/bdskew"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/deps"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/installer"
	"github.com/steveyegge/gastown/internal/notify"
	"github.com/steveyegge/gastown/internal/update"
	"github.com/steveyegge/gastown/internal/workspace"
)

const (
	// updateHeartbeatInterval is how often a running job refreshes its
	// heartbeat, so a hung job looks different from a slow one.
	updateHeartbeatInterval = 15 * time.Second

	// updateDrainTimeout, updateDrainIdleAfter and updateDrainPoll bound the
	// wait for working polecats; a working seat silent for the idle window
	// counts as drained.
	updateDrainTimeout   = 30 * time.Minute
	updateDrainIdleAfter = 5 * time.Minute
	updateDrainPoll      = 15 * time.Second

	// updateRestartWait and updateRestartPoll bound the wait for the daemon to
	// come back on the new build.
	updateRestartWait = 15 * time.Minute
	updateRestartPoll = 15 * time.Second

	// updateHealthWait and updateHealthPoll bound the wait, after the restart,
	// for a health line that is still settling: minutes cover a first pass of
	// the town's checks on a loaded host, so a good roll is not recorded
	// partial on a late tick.
	updateHealthWait = 5 * time.Minute
	updateHealthPoll = 10 * time.Second

	// updateRunIDSuffixBytes is how much entropy the run id's suffix carries.
	updateRunIDSuffixBytes = 4

	// updateRunIDLayout is the run id's timestamp: UTC, to the second.
	updateRunIDLayout = "20060102T150405Z"
)

// updateRequest is the command line, parsed into the shape runUpdate takes.
type updateRequest struct {
	DryRun     bool
	Skip       []string
	Only       []string
	Force      bool
	JSON       bool
	FromDaemon bool
	// AllowRollback permits an install of an older commit than the running
	// one. The automatic update Job never passes it — the admission policy
	// fixes that Job's arguments — so it is for the overseer's by-hand
	// rollback.
	AllowRollback bool
	// Images is the values file the install takes the daemon image from by
	// digest; empty runs the install as it always has.
	Images string
	// PodContext and PodNamespace name the Deployment of a daemon that runs as a
	// pod. They are given together or not at all. PodInCluster names the same
	// Deployment in the cluster the job runs in, with PodNamespace and no context.
	PodContext   string
	PodNamespace string
	PodInCluster bool
}

// podContextUsage, podNamespaceUsage and podInClusterUsage are the pod flags'
// help, shared by gt update and gt update rollback.
const (
	podContextUsage   = "The kubectl context of a daemon that runs as a pod; with --pod-namespace, the daemon's build and image pair move through that Deployment"
	podNamespaceUsage = "The namespace of a daemon that runs as a pod; given with --pod-context or --pod-in-cluster"
	podInClusterUsage = "The daemon runs as a pod in the cluster this job runs in; with --pod-namespace, and instead of --pod-context, kubectl uses the pod's service account"
)

// podDaemonTarget names the Deployment a daemon that runs as a pod is in. A run
// that names one moves that Deployment's pair and reads the daemon's build from
// its pod, in place of the container daemon and the daemon state file. InCluster
// means kubectl runs with no context, in the cluster the pod is in.
type podDaemonTarget struct {
	Context   string
	Namespace string
	InCluster bool
	// Deployment is the daemon's Deployment, which the render names k8sdaemon.Name.
	Deployment string
}

// podDaemonFromFlags turns the pod flags into the target a run names, or nil
// when none is given. With inCluster, the target names a namespace and no
// context, and only in a pod (inPod); without it the flags are given together:
// one without the other, or a value that is blank or that kubectl would refuse,
// is refused here, before the update lock is taken or any step runs.
func podDaemonFromFlags(kubeContext, namespace string, inCluster, inPod bool) (*podDaemonTarget, error) {
	if inCluster {
		return podDaemonInClusterFromFlags(kubeContext, namespace, inPod)
	}
	if kubeContext == "" && namespace == "" {
		return nil, nil
	}
	if kubeContext == "" || namespace == "" {
		return nil, errors.New("--pod-context and --pod-namespace must be given together")
	}
	target := podDaemonTarget{
		Context:    strings.TrimSpace(kubeContext),
		Namespace:  strings.TrimSpace(namespace),
		Deployment: k8sdaemon.Name,
	}
	if err := checkPodContext(target.Context); err != nil {
		return nil, fmt.Errorf("--pod-context: %w", err)
	}
	if err := checkPodNamespace(target.Namespace); err != nil {
		return nil, fmt.Errorf("--pod-namespace: %w", err)
	}
	return &target, nil
}

// podDaemonInClusterFromFlags is podDaemonFromFlags for --pod-in-cluster: the
// process must be in a pod, since kubectl with no context uses whatever kubeconfig
// the process has outside one; a namespace is required, and a context is refused,
// since the pod's kubectl has no named context.
func podDaemonInClusterFromFlags(kubeContext, namespace string, inPod bool) (*podDaemonTarget, error) {
	if !inPod {
		return nil, errors.New("--pod-in-cluster runs only inside a pod, and KUBERNETES_SERVICE_HOST is not set")
	}
	if kubeContext != "" {
		return nil, errors.New("--pod-in-cluster and --pod-context cannot be given together")
	}
	if namespace == "" {
		return nil, errors.New("--pod-in-cluster needs --pod-namespace")
	}
	target := podDaemonTarget{
		Namespace:  strings.TrimSpace(namespace),
		InCluster:  true,
		Deployment: k8sdaemon.Name,
	}
	if err := checkPodNamespace(target.Namespace); err != nil {
		return nil, fmt.Errorf("--pod-namespace: %w", err)
	}
	return &target, nil
}

// podImagesRequiredMessage is the refusal for a pod-target run that would select
// the install step without --images: the host install would build and install the
// Mac binary, and the pod's build never changes, so the run fails at verify.
const podImagesRequiredMessage = "a pod target (--pod-context or --pod-in-cluster) needs --images: only an image pair moves a pod's daemon, so a run without it would build and install the Mac binary and then fail at verify because the pod's build never changes; pass --images <values file> (gt update images writes it), or --skip install to run the other steps"

// refusePodInstallWithoutImages refuses a pod-target run that selects the install
// step and names no image pair. The install step is selected unless --skip names
// it or --only names other steps, the rule applySelection applies. A --dry-run is
// refused too, since its plan would show the host install for a pod.
func refusePodInstallWithoutImages(pod *podDaemonTarget, images string, skip, only map[update.StepName]bool) error {
	if pod == nil || images != "" {
		return nil
	}
	if skip[update.StepInstall] || (len(only) > 0 && !only[update.StepInstall]) {
		return nil
	}
	return errors.New(podImagesRequiredMessage)
}

// refusePodImagesWithoutBd refuses a pod-target run whose --images values file
// records no bd gateway image. An ok pod roll writes the town's own copy of that file,
// and the town's compose unit takes its bd image from the copy and refuses to start
// without the key (doltComposeUnitFor), so the run would leave the town unable to start
// its bd. A run with no pod target is not refused, with or without the key.
func refusePodImagesWithoutBd(pod *podDaemonTarget, images string, values imagevalues.Values) error {
	if pod == nil || images == "" || values.Bd != "" {
		return nil
	}
	return fmt.Errorf("the --images values file %s records no bd key: a pod target needs the bd gateway image the file names, so the pod's bd is the one the gateway runs; re-run gt update images --bd for commit %s so the file records bd", images, values.Commit)
}

// podProbeBound bounds one kubectl exec the pod probe makes. It is far under the
// restart wait, so a hung exec is one failed poll inside the wait, not a hang past it.
const podProbeBound = time.Minute

// podVerifyProbes is the run's probes with the daemon's build read from the pod.
// Every other probe is the one the run already had.
type podVerifyProbes struct {
	update.VerifyProbes
	target podDaemonTarget
	run    update.RunFunc
}

// readyPassthrough relays the readiness answer of the probe set a pod wrapper
// carries. An embedded update.VerifyProbes interface promotes only its own four
// methods, so a wrapper that embeds it drops the inner set's Ready and the roll's
// health check falls back to the line rule (gt-v5eh75). A wrapper embeds this
// only when the inner set answers Ready, so a set that cannot answer readiness
// never becomes a ReadyProbes and keeps the line rule.
type readyPassthrough struct {
	update.ReadyProbes
}

// podVerifyReadyProbes is podVerifyProbes over a probe set that answers
// readiness, carrying the answer through to the health check.
type podVerifyReadyProbes struct {
	podVerifyProbes
	readyPassthrough
}

var _ update.ReadyProbes = podVerifyReadyProbes{}

// podCrashReadyProbes is podCrashProbes over a probe set that answers readiness.
// Both wrappers are embedded by value, so the pair and crash extensions survive
// beside the readiness answer.
type podCrashReadyProbes struct {
	podCrashProbes
	readyPassthrough
}

var _ update.ReadyProbes = podCrashReadyProbes{}
var _ update.CrashProbes = podCrashReadyProbes{}
var _ update.PairProbes = podCrashReadyProbes{}

// podVerifyProbesFor wraps p in the pod's verify probes, keeping the readiness
// answer p gives. The wrapper alone embeds only update.VerifyProbes, so without
// the ready shape the health check would never ask the town whether it can take
// traffic and a RED queue-state line would fail a roll that succeeded.
func podVerifyProbesFor(p update.VerifyProbes, target podDaemonTarget, run update.RunFunc) update.VerifyProbes {
	w := podVerifyProbes{VerifyProbes: p, target: target, run: run}
	if ready, ok := p.(update.ReadyProbes); ok {
		return podVerifyReadyProbes{podVerifyProbes: w, readyPassthrough: readyPassthrough{ReadyProbes: ready}}
	}
	return w
}

// podCrashProbesFor wraps inner in the crash probe's pair probes, keeping the
// readiness answer inner gives.
func podCrashProbesFor(inner update.VerifyProbes, label podImageLabelProbes, target podDaemonTarget, run update.RunFunc, clock update.Clock) update.VerifyProbes {
	label.VerifyProbes = inner
	w := podCrashProbes{podImageLabelProbes: label, target: target, run: run, clock: clock}
	if ready, ok := inner.(update.ReadyProbes); ok {
		return podCrashReadyProbes{podCrashProbes: w, readyPassthrough: readyPassthrough{ReadyProbes: ready}}
	}
	return w
}

// GTVersion is the build the pod's gt runs, read through kubectl exec under
// podProbeBound. The embedded probe reads the executable of the run, which in
// the update Job is the build the Job was started from, not the build the cycle
// installed; the pod carries the installed build, so the pod is read instead.
func (p podVerifyProbes) GTVersion(ctx context.Context) (string, error) {
	return p.podCommit(ctx)
}

// DaemonVersion is the build the pod's daemon runs, read through kubectl exec
// under podProbeBound.
func (p podVerifyProbes) DaemonVersion(ctx context.Context) (string, error) {
	return p.podCommit(ctx)
}

// podCommit reads the pod's commit under podProbeBound. GTVersion and
// DaemonVersion both read the pod, so the two checks name one build.
func (p podVerifyProbes) podCommit(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, podProbeBound)
	defer cancel()
	return podDaemonCommit(ctx, p.run, p.target.Context, p.target.Namespace, p.target.Deployment, p.target.InCluster)
}

// podInstalledProbes is the run's plan probes with the installed build read from
// the daemon's pod. Every other probe is the one the run already had. A run in
// the update Job is a different build from the daemon it updates, so the build
// the process runs is not the installed build.
type podInstalledProbes struct {
	update.Probes
	target podDaemonTarget
	run    update.RunFunc
}

// InstalledSHA is the build the pod's daemon runs, read through kubectl exec
// under podProbeBound.
func (p podInstalledProbes) InstalledSHA(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, podProbeBound)
	defer cancel()
	return podDaemonCommit(ctx, p.run, p.target.Context, p.target.Namespace, p.target.Deployment, p.target.InCluster)
}

// podDaemonDeps moves the run's daemon probe to the pod. Without a target the
// deps are returned as they are, so a run without the flags reads the state file
// as it always has.
func podDaemonDeps(seams updateSeams, deps update.Deps, pod *podDaemonTarget) (update.Deps, error) {
	if pod == nil {
		return deps, nil
	}
	if seams.PodRun == nil {
		return update.Deps{}, errors.New("no pod command runner is wired")
	}
	deps.Verify = podVerifyProbesFor(deps.Verify, *pod, seams.PodRun)
	if deps.Probes != nil {
		deps.Probes = podInstalledProbes{Probes: deps.Probes, target: *pod, run: seams.PodRun}
	}
	return deps, nil
}

// podCrashProbes is a pod-target run's verify probes with the crash probe the
// restart wait asks on every poll: the daemon Deployment's newest pod is read
// through kubectl, so a pod that cannot come up ends the wait at once instead of
// holding it for the whole restart bound. The pair probes are embedded by value
// so this type keeps their extension too; an embedded update.VerifyProbes
// interface would carry the four base probes and silently drop update.PairProbes.
type podCrashProbes struct {
	podImageLabelProbes
	target podDaemonTarget
	run    update.RunFunc
	// clock stamps the reviewed pod's age. Nil is the real clock.
	clock update.Clock
}

var _ update.CrashProbes = podCrashProbes{}
var _ update.PairProbes = podCrashProbes{}

// PodCrashing is the daemon Deployment's newest pod, read through kubectl under
// podProbeBound and judged by podDaemonCrashing.
func (p podCrashProbes) PodCrashing(ctx context.Context) (bool, string, error) {
	now := time.Now()
	if p.clock != nil {
		now = p.clock.Now()
	}
	return podDaemonCrashing(ctx, p.run, p.target, now)
}

// updateSelectableSteps names the steps --skip and --only accept, in the order
// a run works through them. The plan is not selectable: it always runs.
var updateSelectableSteps = []update.StepName{
	update.StepDrain,
	update.StepMaintenance,
	update.StepInstall,
	update.StepRestart,
	update.StepVerify,
	update.StepLift,
}

// updateSeams are the command's dependencies: the town lookup, the effects
// builder and the orchestrator. Production passes the real ones; a test passes
// fakes, so no test swaps a package variable.
type updateSeams struct {
	FindTownRoot func() (string, error)
	DepsFactory  func(townRoot string) (update.Deps, error)
	Run          func(context.Context, update.Deps, update.Options) (update.State, error)
	// Images wires the images subcommand's registry reads and values write.
	Images updateImagesSeams
	// BdBase wires the bd-base subcommand's registry read and pin write.
	BdBase updateBdBaseSeams
	// ImageSwap is the daemon's swap a digest install and a rollback put a pair
	// in force through.
	ImageSwap func(townRoot string) (update.ImageSwap, error)
	// Notifier raises the escalation for a daemon that could not be restored.
	Notifier func(townRoot string) notify.Notifier
	// PodRun runs kubectl for a daemon that runs as a pod: the pair's patch and
	// rollout, and the daemon's build read from the pod. A run given the pod
	// flags uses it in place of ImageSwap and the state-file probe.
	PodRun update.RunFunc
	// InPod reports whether this process runs in a pod, which --pod-in-cluster
	// requires. Nil reports false, so an in-cluster run with no seam is refused.
	InPod func() bool
	// WriteTownValues writes the town's own values file after an ok pod roll, the
	// copy the render and the pair-ready check read. A run that needs the write
	// with no seam wired is refused, as podDaemonDeps refuses a nil PodRun: a
	// skipped write leaves the town's copy stale, which rolls the daemon back.
	WriteTownValues func(path string, v imagevalues.Values) error
	// PinnedSecretsManifest reads deploy/daemon/secrets.yaml at commit from the
	// gastown rig's clone. An ok pod roll writes that copy into the town's
	// checkout for the drift compare, so the compare reads the manifest the
	// pinned images were built with. A nil read refuses the write.
	PinnedSecretsManifest func(townRoot, commit string) ([]byte, error)
	// Preflight runs the daemon's pre-roll checks over a town root. A digest
	// install runs it before anything is installed or swapped, in this process,
	// so it is the new image's own gt and bd that are checked. The install
	// builds with no seam wired, and its pre-swap gate refuses when it runs: a
	// skipped preflight lets a pair the checks refuse be installed.
	Preflight func(ctx context.Context, townRoot string) []PreflightResult
	// PairLevel is the pre-swap gate's pair-level check reads: the bd pin level
	// the pair's commit carries and the live database's level. A gate with a read
	// unwired refuses its pair rather than swapping a pair it did not check.
	PairLevel pairLevelReads
	// PairDerive is the install's registry re-derivation: the pair the town's
	// registry publishes for a commit, which the pre-swap gate compares the
	// values file against. productionUpdateSeams binds it to
	// deriveUpdateImagesPair over the images seams, read with the viewer
	// credential the update Job mounts. A digest install with no derivation
	// wired refuses every pair through pairMatchesRegistry: a missing derivation
	// is never a match.
	PairDerive deriveFunc
	// Ancestry is the pre-swap gate's downgrade read: whether the pair's commit
	// descends from the running one. productionUpdateSeams binds it to the
	// gastown rig's bare clone, the repository the pair-level check reads. A
	// gate with the read unwired refuses every pair whose commit differs from
	// the running one.
	Ancestry ancestryRead
	// WaitForgejoDNS waits until cluster DNS answers forgejo with a cluster
	// address before the run reads Forgejo. productionUpdateSeams binds it to
	// waitForRegistryDNS; a nil seam skips the wait.
	WaitForgejoDNS func(ctx context.Context, host string) error
}

// inPod reports whether the run's process is in a pod: a nil InPod is not.
func (s updateSeams) inPod() bool {
	return s.InPod != nil && s.InPod()
}

// runsInPod reports whether the environment getenv reads names a pod. Kubernetes
// sets podEnv in every pod, as it does for the profile command's rehearsal check.
func runsInPod(getenv func(string) string) bool {
	return getenv(podEnv) != ""
}

// productionUpdateSeams wires the real town, effects and orchestrator.
func productionUpdateSeams() updateSeams {
	images := productionUpdateImagesSeams()
	return updateSeams{
		FindTownRoot: workspace.FindFromCwdOrError,
		DepsFactory:  realUpdateDeps,
		Run:          update.Run,
		Images:       images,
		// The install's pre-swap gate re-derives the pair from the same registry
		// the images subcommand reads, with the viewer credential the update Job
		// mounts.
		PairDerive: installPairDerive(images),
		BdBase:     productionUpdateBdBaseSeams(),
		ImageSwap:  realImageSwap,
		PodRun:     realRunFunc(),
		InPod:      func() bool { return runsInPod(os.Getenv) },
		// An in-cluster run waits for cluster DNS to answer forgejo before it
		// reads Forgejo, since a pod just after boot can get the host's loopback.
		WaitForgejoDNS: waitForRegistryDNS,
		// A pod roll leaves the town's own values file at the pair it rolled to,
		// so the town's readers see it without an overseer copying the file.
		WriteTownValues:       imagevalues.Write,
		PinnedSecretsManifest: townPinnedSecretsManifest,
		Preflight:             runPreflightChecks,
		// The pair-level check reads the pair's bd pin and level from the rigs'
		// bare clones and the database's level through the town's own store.
		PairLevel: pairLevelReads{
			PinLevel: daemon.PairBdLevel,
			Database: townDatabaseLevel,
		},
		// The downgrade check asks the same rig clone whether the pair's commit
		// descends from the running one.
		Ancestry: townAncestry,
		Notifier: func(townRoot string) notify.Notifier {
			return &notify.CLI{Dir: townRoot}
		},
	}
}

// updateCmd is the `gt update` job and its status reader.
var updateCmd = newUpdateCmd()

func init() {
	rootCmd.AddCommand(updateCmd)
}

// newUpdateCmd builds the production command; a test calls newUpdateCmdWith
// for fresh flag state over its own seams.
func newUpdateCmd() *cobra.Command {
	return newUpdateCmdWith(productionUpdateSeams())
}

// newUpdateCmdWith builds the command over seams.
func newUpdateCmdWith(seams updateSeams) *cobra.Command {
	return newUpdateCmdOn(&updateRequest{}, seams)
}

// newUpdateCmdOn builds the command over seams, reading its flags into req so
// the request a run gets is the one the command line wrote.
func newUpdateCmdOn(req *updateRequest, seams updateSeams) *cobra.Command {
	c := &cobra.Command{
		Use:     "update",
		GroupID: GroupConfig,
		Short:   "Install the latest build as one job; the daemon's reconciler runs maintenance",
		Long: `Install the latest build as one job. gt update does not run maintenance: the
daemon's reconciler does.

A run takes the update lock, plans which steps have work, then drains the
polecats, builds and installs the new binary, waits for the daemon's restart,
verifies the town and releases its hold. The plan is printed first, and
--dry-run stops there.

With --images, the install also moves the container daemon to the daemon and
polecat image pair the values file names, by digest. The pair the daemon ran
before is recorded first; a daemon that does not come back on the new pair is
restored to it, and a restore that fails escalates. gt update rollback puts that
recorded pair back.

--pod-context and --pod-namespace, given together, name the Deployment of a
daemon that runs as a pod: the pair moves that Deployment, and the daemon's
build is read from its pod rather than the state file. A pod target's install
needs --images: only an image pair moves the pod's daemon, so a run that would
install without one is refused, and --skip install runs the other steps.
--pod-in-cluster with --pod-namespace names the same Deployment with no
context, for a job that runs in the cluster the pod is in. A pod run takes no
dispatch hold and plans neither the drain nor the lift: the pod's daemon
finishes its landing step and starts nothing new when it is stopped.

Exit status: 0 for an ok run or a dry run, 1 failed, 3 partial, 4 aborted,
5 when another run holds the lock, 130 when interrupted.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runUpdate(cmd, *req, seams)
		},
	}
	c.Flags().BoolVar(&req.DryRun, "dry-run", false, "Print the plan and change nothing")
	c.Flags().StringArrayVar(&req.Skip, "skip", nil, "Skip a step (repeatable): "+updateStepNames())
	c.Flags().StringArrayVar(&req.Only, "only", nil, "Run only a step (repeatable): "+updateStepNames())
	c.Flags().BoolVar(&req.Force, "force", false, "Plan an install even when the installed build is main")
	c.Flags().BoolVar(&req.JSON, "json", false, "Print the final state as JSON instead of the text report")
	c.Flags().BoolVar(&req.FromDaemon, "from-daemon", false, "Record the run's source as daemon instead of manual")
	c.Flags().BoolVar(&req.AllowRollback, "allow-rollback", false, "Allow an install of an older commit than the running one")
	c.Flags().StringVar(&req.Images, "images", "", "Install the daemon image by digest from this values file (gt update images writes it)")
	c.Flags().StringVar(&req.PodContext, "pod-context", "", podContextUsage)
	c.Flags().StringVar(&req.PodNamespace, "pod-namespace", "", podNamespaceUsage)
	c.Flags().BoolVar(&req.PodInCluster, "pod-in-cluster", false, podInClusterUsage)
	// The status reader shares the parent's town lookup, so both commands read
	// the same town root, and it reads the wall clock for a heartbeat's age.
	c.AddCommand(newUpdateStatusCmd(updateStatusSeams{FindTownRoot: seams.FindTownRoot, Now: time.Now}))
	c.AddCommand(newUpdateRollHoldCmd(updateRollHoldSeams{FindTownRoot: seams.FindTownRoot, Environ: os.Getenv}, false))
	c.AddCommand(newUpdateRollHoldCmd(updateRollHoldSeams{FindTownRoot: seams.FindTownRoot, Environ: os.Getenv}, true))
	c.AddCommand(newUpdateImagesCmd(seams.Images))
	c.AddCommand(newUpdateBdBaseCmd(seams.BdBase))
	c.AddCommand(newUpdateRollbackCmd(seams))
	return c
}

// runUpdate runs one update job over seams and turns its outcome into an exit
// status.
func runUpdate(cmd *cobra.Command, req updateRequest, seams updateSeams) error {
	out := cmd.OutOrStdout()
	errOut := cmd.ErrOrStderr()

	skip, err := parseUpdateSelection(req.Skip)
	if err != nil {
		return err
	}
	only, err := parseUpdateSelection(req.Only)
	if err != nil {
		return err
	}
	pod, err := podDaemonFromFlags(req.PodContext, req.PodNamespace, req.PodInCluster, seams.inPod())
	if err != nil {
		return err
	}
	if err := refusePodInstallWithoutImages(pod, req.Images, skip, only); err != nil {
		return err
	}
	// imagesValues is the pair the run installs: the pod probes check against it,
	// and an ok pod roll writes the town's own copy of the file from it. It is read
	// before any town or cluster work, so a pod target whose file records no bd key
	// is refused before the run touches anything.
	var imagesValues imagevalues.Values
	if pod != nil && req.Images != "" {
		imagesValues, err = imagevalues.Load(req.Images)
		if err != nil {
			return fmt.Errorf("the --images values file: %w", err)
		}
		if err := refusePodImagesWithoutBd(pod, req.Images, imagesValues); err != nil {
			return err
		}
	}
	if req.PodInCluster && seams.WaitForgejoDNS != nil {
		if err := seams.WaitForgejoDNS(cmd.Context(), forgejo.PlaintextHost); err != nil {
			return err
		}
	}

	townRoot, err := seams.FindTownRoot()
	if err != nil {
		return fmt.Errorf("finding the town root: %w", err)
	}
	deps, err := seams.DepsFactory(townRoot)
	if err != nil {
		return fmt.Errorf("preparing the update: %w", err)
	}
	deps, err = podDaemonDeps(seams, deps, pod)
	if err != nil {
		return fmt.Errorf("preparing the pod daemon: %w", err)
	}
	// A pod target installs the commit its images file records: main's tip keeps
	// moving while the pair for one green commit is rolled, and the digest install
	// refuses a file for any other commit than the run's target.
	if pod != nil {
		// The Job runs in a pod with no docker, so the image label of the target
		// pair is read from the registry the --images file names, and the pair's
		// two records are read from the Deployment and the daemon pod.
		// A run that names no --images names no target pair, so wantPolecat is
		// empty and both pair checks fail: verify never passes a pair the run
		// did not name, and it reads neither record to say so.
		// The crash probe wraps those probes: the restart wait reads the daemon
		// Deployment's newest pod through it, so a pod that cannot come up ends
		// the wait at once.
		// It is set on deps.Verify here, before digestInstaller reads it into the
		// digest install's probes, because imageDeps is shared with rollback and a
		// probe set there would reach the restore too.
		deps.Verify = podCrashProbesFor(deps.Verify, podImageLabelProbes{
			label:       podTargetImageLabel(seams.Images, townRoot, req.Images),
			wantPolecat: podRefDigest(imagesValues.Polecat),
			annotation:  podTargetAnnotation(*pod, seams.PodRun),
			devTag:      podTargetDevTag(*pod, seams.PodRun),
			// The sweep check reads the daemon pod's launch-smoke record, judges
			// it against the running daemon's start, and waits one poll between
			// reads of a record the daemon has not written yet.
			sweep:      podSweepSmokeRecord(*pod, seams.PodRun),
			sweepStart: daemonStateStart,
			sweepWait:  podSweepPoll,
		}, *pod, seams.PodRun, deps.Clock)
	}
	if req.Images != "" {
		deps.Installer, err = digestInstaller(seams, townRoot, deps, req.Images, pod, out, req.AllowRollback)
		if err != nil {
			return fmt.Errorf("preparing the daemon image install: %w", err)
		}
	}

	release, err := update.AcquireLock(update.Dir(townRoot))
	if errors.Is(err, update.ErrLocked) {
		return reportUpdateLocked(errOut, deps.Store)
	}
	if err != nil {
		return fmt.Errorf("taking the update lock: %w", err)
	}
	// Every way out of the run drops the lock; the explicit release below
	// frees it before the report is printed and this defer covers an early
	// return. AcquireLock's release is safe to call more than once.
	defer release()

	ctx, stopSignals := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	ticker := time.NewTicker(updateHeartbeatInterval)
	defer ticker.Stop()
	stopHeartbeat := startUpdateHeartbeat(ctx, deps.Store, ticker.C, deps.Clock, updateHeartbeatError(errOut))

	opts := updateOptions(req, skip, only)
	// A pod target plans its Dolt maintenance as not run, since the pod has no
	// Dolt data; the host runs that cycle. The plan's other steps are planned as
	// they are for any run.
	opts.PodTarget = pod != nil
	if pod != nil && req.Images != "" {
		opts.ImagesCommit = imagesValues.Commit
	}
	// Only the digest install skips the host install under a pod target. A pod
	// target with the install step selected and no --images is refused before
	// this point, by refusePodInstallWithoutImages.
	if pod != nil && req.Images != "" {
		opts.HostInstallSkipped = podHostInstallReason
	}
	st, runErr := seams.Run(ctx, deps, opts)
	stopHeartbeat()
	release()

	// A run that stopped without recording how it ended was either interrupted
	// or failed before it could publish an outcome. Cancellation is the
	// command's to name: Run may return only the context's error, and the
	// process must still report "interrupted" and exit 130.
	if !updateOutcomeTerminal(st.Outcome) {
		switch {
		case updateCancelled(ctx, runErr):
			st.Outcome = update.OutcomeInterrupted
		case runErr != nil:
			fmt.Fprintf(errOut, "gt update: %v\n", runErr)
			return NewSilentExit(1)
		default:
			fmt.Fprintln(errOut, "gt update: the run ended without a terminal outcome")
			return NewSilentExit(1)
		}
	}
	// A pod roll that ends ok leaves the town's own values file at the pair it
	// rolled to: the render and the pair-ready check read that copy, and one left
	// stale rolls the daemon back on the next render. The recorded outcome stays
	// what the run reported, so a failed write is reported after the report.
	var townValuesErr error
	if pod != nil && req.Images != "" && !req.DryRun && st.Outcome == update.OutcomeOK {
		path := imagevalues.PathIn(filepath.Join(townRoot, "gastown"))
		townValuesErr = writeTownValues(seams.WriteTownValues, path, imagesValues)
		if townValuesErr == nil {
			townValuesErr = writeTownSecretsManifest(seams.PinnedSecretsManifest, townRoot, imagesValues.Commit)
		}
	}
	if err := writeUpdateResult(out, st, req.JSON); err != nil {
		fmt.Fprintf(errOut, "gt update: %v\n", err)
		return NewSilentExit(1)
	}
	// A run can end with a terminal outcome and still report a failure to
	// record it, such as a state write after the last step. The outcome decides
	// the exit status; the error is printed after the report rather than
	// replacing it.
	if runErr != nil {
		fmt.Fprintf(errOut, "gt update: %v\n", runErr)
	}
	if townValuesErr != nil {
		fmt.Fprintf(errOut, "gt update: %v\n", townValuesErr)
		return NewSilentExit(1)
	}
	code := updateOutcomeExitCode(st.Outcome)
	if code == 0 {
		return nil
	}
	return NewSilentExit(code)
}

// writeTownValues writes v to path through write, the seam a test fakes. An
// unwired seam is refused rather than skipped: a run that cannot write the town's
// copy has not done its job, and the production command always wires the writer.
func writeTownValues(write func(path string, v imagevalues.Values) error, path string, v imagevalues.Values) error {
	if write == nil {
		return errors.New("no town values writer is wired")
	}
	if err := write(path, v); err != nil {
		return fmt.Errorf("writing the town's images file %s: %w", path, err)
	}
	return nil
}

// writeTownSecretsManifest writes the town's checkout deploy/daemon/secrets.yaml
// from the commit the images pin, so the drift compare reads the manifest those
// images were built with (gt-94auc7). It is rewritten on every ok roll, as the
// values file is, so a copy from an older commit cannot stay. A read the commit
// cannot answer, and a path that cannot be made, both refuse.
func writeTownSecretsManifest(read func(townRoot, commit string) ([]byte, error), townRoot, commit string) error {
	if read == nil {
		return errors.New("no pinned secrets manifest read is wired")
	}
	data, err := read(townRoot, commit)
	if err != nil {
		return fmt.Errorf("reading the pinned secrets manifest at %s: %w", commit, err)
	}
	path := filepath.Join(townRoot, "gastown", secretsManifestRelPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("writing the town's secrets manifest %s from %s: %w", path, commit, err)
	}
	if err := atomicfile.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("writing the town's secrets manifest %s from %s: %w", path, commit, err)
	}
	return nil
}

// townPinnedSecretsManifest reads the secrets manifest at commit from the gastown
// rig's bare clone, the repository the images' pins are read from. A clone or a
// commit that cannot answer is an error.
func townPinnedSecretsManifest(townRoot, commit string) ([]byte, error) {
	return git.NewGit(constants.RigBareRepoPath(filepath.Join(townRoot, "gastown"))).ShowFileBytesAtRev(commit, filepath.ToSlash(secretsManifestRelPath))
}

// updateOutcomeTerminal reports whether the outcome says how the run ended,
// rather than leaving it running or unset.
func updateOutcomeTerminal(outcome update.Outcome) bool {
	switch outcome {
	case update.OutcomeOK, update.OutcomeFailed, update.OutcomePartial, update.OutcomeAborted, update.OutcomeInterrupted:
		return true
	default:
		return false
	}
}

// updateCancelled reports whether the run was interrupted: the command's
// context ended, or the orchestrator returned that error itself.
func updateCancelled(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// parseUpdateSelection turns repeated --skip or --only names into the plan
// selection. An unknown name is an error that lists the valid ones.
func parseUpdateSelection(names []string) (map[update.StepName]bool, error) {
	if len(names) == 0 {
		return nil, nil
	}
	selection := make(map[update.StepName]bool, len(names))
	for _, name := range names {
		step, ok := updateStepNamed(name)
		if !ok {
			return nil, fmt.Errorf("unknown update step %q; the valid steps are %s", name, updateStepNames())
		}
		selection[step] = true
	}
	return selection, nil
}

// updateStepNamed reports the step name that matches, so a typo is refused
// rather than silently selecting nothing.
func updateStepNamed(name string) (update.StepName, bool) {
	for _, step := range updateSelectableSteps {
		if string(step) == name {
			return step, true
		}
	}
	return "", false
}

// updateStepNames lists the selectable steps for a refusal or a flag's help.
func updateStepNames() string {
	names := make([]string, len(updateSelectableSteps))
	for i, step := range updateSelectableSteps {
		names[i] = string(step)
	}
	return strings.Join(names, ", ")
}

// updateOptions is the run's Options with the command line applied and the
// production wait bounds in place.
func updateOptions(req updateRequest, skip, only map[update.StepName]bool) update.Options {
	source := update.SourceManual
	if req.FromDaemon {
		source = update.SourceDaemon
	}
	return update.Options{
		DryRun: req.DryRun,
		Skip:   skip,
		Only:   only,
		Force:  req.Force,
		Source: source,
		Drain: update.DrainOptions{
			Timeout:   updateDrainTimeout,
			IdleAfter: updateDrainIdleAfter,
			Poll:      updateDrainPoll,
		},
		RestartWait: updateRestartWait,
		RestartPoll: updateRestartPoll,
		HealthWait:  updateHealthWait,
		HealthPoll:  updateHealthPoll,
	}
}

// updateOutcomeExitCode is the process status a finished run asks for. An
// outcome the command does not know is a failure, never a success.
func updateOutcomeExitCode(outcome update.Outcome) int {
	switch outcome {
	case update.OutcomeOK:
		return 0
	case update.OutcomeFailed:
		return 1
	case update.OutcomePartial:
		return 3
	case update.OutcomeAborted:
		return 4
	case update.OutcomeInterrupted:
		return 130
	default:
		return 1
	}
}

// writeUpdateResult prints the run's record: the plan, every step's result and
// the outcome, or the whole state as JSON when asked.
func writeUpdateResult(w io.Writer, st update.State, asJSON bool) error {
	if asJSON {
		return writeUpdateJSON(w, st)
	}
	writeUpdateReport(w, st)
	return nil
}

// writeUpdateJSON writes v as indented JSON. A value the JSON package cannot
// marshal fails it; a run's State never does, but the error is returned rather
// than dropped.
func writeUpdateJSON(w io.Writer, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the update state: %w", err)
	}
	_, err = fmt.Fprintln(w, string(data))
	return err
}

// writeUpdateReport is the text form: the plan the run started with, one line
// per step with its result and detail, then the outcome.
func writeUpdateReport(w io.Writer, st update.State) {
	if st.RunID != "" {
		fmt.Fprintf(w, "run: %s\n", st.RunID)
	}
	if st.Target.SHA != "" || st.Target.InstalledSHA != "" {
		fmt.Fprintf(w, "target: %s (installed: %s)\n", st.Target.SHA, st.Target.InstalledSHA)
	}
	for _, step := range st.Steps {
		action := "skip"
		if step.WillRun {
			action = "run"
		}
		fmt.Fprintf(w, "plan %s: %s: %s\n", step.Name, action, step.Reason)
	}
	for _, step := range st.Steps {
		fmt.Fprintf(w, "%s: %s", step.Name, step.Result)
		if step.Detail != "" {
			fmt.Fprintf(w, ": %s", step.Detail)
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "outcome: %s\n", st.Outcome)
}

// reportUpdateLocked prints which run holds the lock. A holder that has not
// written its state yet is distinguished from one whose record cannot be read,
// so the operator never sees an unreadable record reported as no run.
func reportUpdateLocked(w io.Writer, store *update.Store) error {
	fmt.Fprintln(w, "another update run holds the lock")
	st, err := store.Read()
	if errors.Is(err, update.ErrNoState) {
		fmt.Fprintln(w, "it has not written its state yet")
		return NewSilentExit(5)
	}
	if err != nil {
		fmt.Fprintf(w, "the running run's state could not be read: %v\n", err)
		return NewSilentExit(5)
	}
	fmt.Fprintf(w, "run %s: step %s, started %s\n", st.RunID, st.Current, st.StartedAt.Format(time.RFC3339))
	return NewSilentExit(5)
}

// startUpdateHeartbeat runs the run's heartbeat until the returned stop
// function is called. Stop waits for the heartbeat to return, so no heartbeat
// write can follow the run's last state write or outlive the lock.
func startUpdateHeartbeat(ctx context.Context, store *update.Store, ticks <-chan time.Time, clock update.Clock, onError func(error)) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		update.RunHeartbeat(ctx, store, ticks, clock, onError)
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
}

// updateHeartbeatError reports a heartbeat write failure. A missing current
// state is the normal state before the run's first write and is ignored;
// every other failure is printed, because state.json is how the daemon and the
// dashboard see the job.
func updateHeartbeatError(w io.Writer) func(error) {
	return func(err error) {
		if errors.Is(err, update.ErrNoCurrent) {
			return
		}
		fmt.Fprintf(w, "gt update: heartbeat: %v\n", err)
	}
}

// realUpdateDeps wires the run's real effects: the state store, the plan and
// verify probes, the seat probe, the hold and the installer, all under one
// clock.
func realUpdateDeps(townRoot string) (update.Deps, error) {
	clock := updateClock{}
	repoRoot, err := installer.SourceCheckout(townRoot)
	if err != nil {
		return update.Deps{}, err
	}
	installer, err := realUpdateInstaller(townRoot)
	if err != nil {
		return update.Deps{}, err
	}
	return update.Deps{
		Clock: clock,
		Sleep: updateSleep,
		Store: &update.Store{Dir: update.Dir(townRoot)},
		Probes: newUpdateProbes(updateProbeEnv{
			TownRoot: townRoot,
			RepoRoot: repoRoot,
		}),
		Seats:     newSeatProbe(realSeatProbeEnv(townRoot)),
		Hold:      update.NewHold(townRoot, updateFiles{}),
		Installer: installer,
		Verify: newVerifyProbes(verifyProbeEnv{
			// The CI-built values file sits in the rig's repository, which the
			// town keeps under its gastown directory.
			ValuesDir: func() string { return filepath.Join(townRoot, "gastown") },
		}),
		// The drift compare reads the record the run's own town holds, and its
		// captured lines never reach the run's output.
		RenderDrift: realRenderDrift(renderDriftDepsAt(townRoot)),
		NewRunID:    newUpdateRunID,
		Log:         os.Stderr,
	}, nil
}

// realUpdateInstaller builds the installer over the town's daemon settings. A
// settings file that does not parse is returned rather than ignored, so the
// trim environment never silently covers the wrong engine.
func realUpdateInstaller(townRoot string) (update.Installer, error) {
	patrol, err := loadUpdatePatrolConfig(townRoot)
	if err != nil {
		return nil, err
	}
	return newExecInstaller(townRoot, realRunFunc(), patrol)
}

// podHostInstallReason is why a run with a pod target installs nothing on the
// host: the daemon runs in the pod, so there is no Mac build to make.
const podHostInstallReason = "pod target"

// digestInstaller makes the install step a digest install over the values file
// at path: the host install the cycle runs first, then the daemon moved to the
// pair the file names. A run with a pod target skips the host install. The file
// is read here as well, so a file that does not parse stops the run before any
// polecat is drained. out receives the swap's progress lines. allowRollback is
// the run's flag: it lets the pre-swap gate accept a pair older than the running
// commit.
func digestInstaller(seams updateSeams, townRoot string, deps update.Deps, path string, pod *podDaemonTarget, out io.Writer, allowRollback bool) (update.Installer, error) {
	if _, err := imagevalues.Load(path); err != nil {
		return nil, fmt.Errorf("the --images values file: %w", err)
	}
	images, err := imageDeps(seams, townRoot, deps, pod, out)
	if err != nil {
		return nil, err
	}
	inner := deps.Installer
	if pod != nil {
		inner = update.SkippedInstaller{Reason: podHostInstallReason}
	}
	// The town's pre-roll checks gate the install: they run before anything is
	// installed or swapped, in this process, which is the new image's own gt and
	// bd. The running commit is read through the install's verify probes, so a
	// build the gate cannot read is refused before anything changes. The
	// pair-level check reads the bd pin the pair installs, which the preflight's
	// own checks, run by the image that is running now, do not. The registry
	// match re-derives the pair for the file's commit, so a file the registry
	// does not publish is refused before anything changes. The install holds the
	// gate, so the commit it records has one owner.
	gate := preSwapPreflight(townRoot, seams.Preflight, seams.PairLevel, seams.PairDerive, images.Verify, allowRollback, seams.Ancestry, out)
	install := &update.DigestInstaller{
		Inner:   inner,
		Path:    path,
		Images:  images,
		PreSwap: gate.check,
	}
	if pod != nil {
		// The pod's pair is checked once the swap reports it: its daemon's image
		// ids, the sandbox registry's dev tag read through the daemon pod, and
		// then the values file goes into the pod.
		install.PairCheck = podPairCheck{
			Run:        seams.PodRun,
			Target:     *pod,
			ValuesPath: path,
			Clock:      deps.Clock,
			Sleep:      deps.Sleep,
		}.Check
	}
	return install, nil
}

// pairLevelReads is the pair-level pre-swap check's two reads: the bd pin a
// commit's image pins name and the schema level that pin carries, and the live
// database's schema level. A nil read is unwired, and the gate refuses rather
// than passing a pair it could not check.
type pairLevelReads struct {
	// PinLevel returns the bd pin the image pins at commit name and the schema
	// level that bd commit carries.
	PinLevel func(ctx context.Context, townRoot, commit string) (pin string, level int, err error)
	// Database returns the live database's schema level.
	Database func(ctx context.Context, townRoot string) (int, error)
}

// ancestryRead reports whether commit a is an ancestor of commit b in the town's
// repository at townRoot. A read that fails is an error, and the pre-swap gate
// refuses on it: a failure is not a "not an ancestor".
type ancestryRead func(townRoot, a, b string) (bool, error)

// townAncestry reads ancestry from the gastown rig's bare clone, the repository
// the pair-level check reads its image pins from. A clone that is missing or
// unreadable is an error, never a "no".
func townAncestry(townRoot, a, b string) (bool, error) {
	return git.NewGit(constants.RigBareRepoPath(filepath.Join(townRoot, "gastown"))).IsAncestor(a, b)
}

// preSwapGate is a digest install's pre-swap gate: the seams a pair is checked
// against, the daemon probe the running commit is read through, the commit that
// read returned, and the downgrade check's inputs. One gate belongs to one
// install's PreSwap.
type preSwapGate struct {
	townRoot string
	// out receives the one line the gate writes when every check passes.
	out           io.Writer
	run           func(context.Context, string) []PreflightResult
	reads         pairLevelReads
	derive        deriveFunc
	verify        update.VerifyProbes
	allowRollback bool
	ancestry      ancestryRead
	running       string
}

// preSwapPreflight builds a digest install's pre-swap gate: it runs the daemon's
// pre-roll checks over townRoot through run and refuses the pair when any check
// failed, naming every failed check and its message; reads the running daemon's
// commit through verify and refuses a build it cannot read; refuses a pair whose
// bd pin carries another schema level than the live database; refuses a pair the
// registry does not derive for its commit, through pairMatchesRegistry; and
// finally refuses a pair whose commit does not descend from the running one,
// through refuseDowngrade, unless allowRollback is set. Once every check has
// passed it writes one line to out naming the pair it compared; a refusal
// writes nothing. A gate that cannot run — no town root, no check seam, no
// daemon probe, or a seam that reports no results — is a failure, never a pass:
// an install nothing checked is not an install the checks passed. A nil derive
// is refused by pairMatchesRegistry itself, a nil ancestry by refuseDowngrade,
// and a nil out discards the line.
func preSwapPreflight(townRoot string, run func(context.Context, string) []PreflightResult, reads pairLevelReads, derive deriveFunc, verify update.VerifyProbes, allowRollback bool, ancestry ancestryRead, out io.Writer) *preSwapGate {
	if out == nil {
		out = io.Discard
	}
	return &preSwapGate{townRoot: townRoot, out: out, run: run, reads: reads, derive: derive, verify: verify, allowRollback: allowRollback, ancestry: ancestry}
}

// check refuses a pair the gate cannot pass, as the preflight check, and records
// the running commit it read. A run that cannot read the commit records none, so
// the gate never reports a commit that run did not read. A pair whose commit
// does not descend from that commit is refused as a downgrade, unless the run
// allows a rollback; a nil ancestry read is left to refuseDowngrade, which
// refuses it. When every check passes, one line records the pair the registry
// matched; a refusal on any check writes nothing.
func (g *preSwapGate) check(ctx context.Context, pair update.ImagePair) error {
	g.running = ""
	switch {
	case g.townRoot == "":
		return update.PairCheckError{Check: update.CheckPreflight, Err: errors.New("the preflight has no town root to check")}
	case g.run == nil:
		return update.PairCheckError{Check: update.CheckPreflight, Err: errors.New("the preflight has no checks wired")}
	case g.verify == nil:
		return update.PairCheckError{Check: update.CheckPreflight, Err: errors.New("the preflight has no daemon probe to read the running commit")}
	}
	if err := preflightFailure(g.run(ctx, g.townRoot)); err != nil {
		return update.PairCheckError{Check: update.CheckPreflight, Err: err}
	}
	running, err := g.verify.DaemonVersion(ctx)
	if err != nil {
		return update.PairCheckError{Check: update.CheckPreflight, Err: fmt.Errorf("reading the running daemon's commit: %w", err)}
	}
	if running == "" {
		return update.PairCheckError{Check: update.CheckPreflight, Err: errors.New("the running daemon reported no commit")}
	}
	g.running = running
	if err := pairLevelSkew(ctx, g.townRoot, pair, g.reads); err != nil {
		return update.PairCheckError{Check: update.CheckPreflight, Err: err}
	}
	if err := pairMatchesRegistry(ctx, g.derive, pairValues(pair)); err != nil {
		return update.PairCheckError{Check: update.CheckPreflight, Err: err}
	}
	var isAncestor ancestryFunc
	if g.ancestry != nil {
		isAncestor = func(a, b string) (bool, error) { return g.ancestry(g.townRoot, a, b) }
	}
	if err := refuseDowngrade(running, pair.Commit, g.allowRollback, isAncestor); err != nil {
		return update.PairCheckError{Check: update.CheckPreflight, Err: err}
	}
	fmt.Fprintf(g.out, "pre-swap: the pair matches the registry: commit %s, daemon %s, polecat %s, bd %s\n",
		pair.Commit, pair.Daemon, pair.Polecat, pair.Bd)
	return nil
}

// pairValues is the values file a pair names: its commit and images, the triple
// the registry derivation is compared against.
func pairValues(pair update.ImagePair) imagevalues.Values {
	return imagevalues.Values{Daemon: pair.Daemon, Polecat: pair.Polecat, Bd: pair.Bd, Commit: pair.Commit}
}

// installPairDerive is a digest install's registry re-derivation: the pair the
// town's registry publishes for a commit, read through the images subcommand's
// seams and the viewer credential the update Job mounts. The bd image is derived
// too, because the Job's init container writes the values file with the bd key.
func installPairDerive(seams updateImagesSeams) deriveFunc {
	return func(ctx context.Context, sha string) (imagevalues.Values, error) {
		return deriveUpdateImagesPair(ctx, seams, sha, true)
	}
}

// pairLevelSkew refuses a pair whose bd pin carries another schema level than
// the live database. The preflight's own checks run the image that is running
// now, so they test the old gt and bd against a database the pair has not
// reached; this check reads the level the pair itself carries, from the same
// pin and lister reads the pair-ready check uses. A pair that names no commit, an
// unwired read, and a failed read are refusals, never a pass.
func pairLevelSkew(ctx context.Context, townRoot string, pair update.ImagePair, reads pairLevelReads) error {
	switch {
	case pair.Commit == "":
		return errors.New("the pair names no commit to read the bd pin at")
	case reads.PinLevel == nil:
		return errors.New("the pair check has no read of the pair's bd pin level")
	case reads.Database == nil:
		return errors.New("the pair check has no read of the database's schema level")
	}
	pin, pinLevel, err := reads.PinLevel(ctx, townRoot, pair.Commit)
	if err != nil {
		return fmt.Errorf("the pair at %s: %w", pair.Commit, err)
	}
	database, err := reads.Database(ctx, townRoot)
	if err != nil {
		return fmt.Errorf("the database's schema level: %w", err)
	}
	if skew := bdskew.Compare(pinLevel, database); skew != nil {
		return fmt.Errorf("the pair at %s pins bd %s at schema level %d, but the database is at %d, so a roll would start a daemon its startup handshake refuses",
			pair.Commit, pin, skew.Pin, skew.Database)
	}
	return nil
}

// townDatabaseLevel reads the live database's schema level the way the bd
// handshake reads it, through the town's own store.
func townDatabaseLevel(ctx context.Context, townRoot string) (int, error) {
	return deps.NewHandshakeStore(ctx, townRoot).SchemaLevel()
}

// preflightFailure names every check that failed and its message, so one pass
// reports every problem the preflight found. A run of no checks at all is a
// failure too, as a preflight that ran nothing has passed nothing.
func preflightFailure(results []PreflightResult) error {
	var failed []string
	for _, result := range results {
		if result.Err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", result.Name, result.Err))
		}
	}
	if len(results) == 0 {
		return errors.New("the preflight ran no checks")
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "; "))
	}
	return nil
}

// imageDeps is the set of effects a digest install and a rollback both reach:
// the record, the daemon swap, the daemon's version probe and clock, the restart
// bound, and the escalation sink. Both callers build it here, so the two cannot
// wire the same swap differently. A seam that is not wired is refused. deps
// carries the probe the run wired, so the pod's probe is set on deps before this
// is called. out receives the pod swap's progress lines.
func imageDeps(seams updateSeams, townRoot string, deps update.Deps, pod *podDaemonTarget, out io.Writer) (update.ImageDeps, error) {
	if (pod == nil && seams.ImageSwap == nil) || seams.Notifier == nil {
		return update.ImageDeps{}, errors.New("no daemon image swap or escalation sink is wired")
	}
	swap, running, err := daemonImageSwap(seams, townRoot, deps, pod, out)
	if err != nil {
		return update.ImageDeps{}, err
	}
	return update.ImageDeps{
		Ledger:  update.FileImageLedger{Dir: update.Dir(townRoot)},
		Running: running,
		Swap:    swap,
		Verify:  deps.Verify,
		Clock:   deps.Clock,
		Sleep:   deps.Sleep,
		Wait:    updateRestartWait,
		Poll:    updateRestartPoll,
		Notify:  seams.Notifier(townRoot),
	}, nil
}

// daemonImageSwap is the swap a digest install and a rollback put a pair in
// force through, and the read of the pair the daemon runs now: the pod's
// Deployment when the run names one, else the container daemon the town's seam
// builds and its record. A run with a pod target has already had its kubectl
// runner checked by podDaemonDeps. out receives the pod swap's progress lines,
// such as the dashboard's skip.
func daemonImageSwap(seams updateSeams, townRoot string, deps update.Deps, pod *podDaemonTarget, out io.Writer) (update.ImageSwap, update.ImageRunningPair, error) {
	if pod != nil {
		// The drain wait's clock and sleep are the run's own, as the crash probe's
		// clock is, so the wait reads one clock the run can fake in a test. Both
		// are required, as the installer's wired requires its own: a swap that
		// waits on a seam nobody chose is refused rather than given a real clock.
		if deps.Clock == nil {
			return nil, nil, errors.New("no clock is wired for the pod swap's drain wait")
		}
		if deps.Sleep == nil {
			return nil, nil, errors.New("no sleep is wired for the pod swap's drain wait")
		}
		swap := podDaemonSwap{
			Context:        pod.Context,
			Namespace:      pod.Namespace,
			InCluster:      pod.InCluster,
			Deployment:     pod.Deployment,
			Run:            seams.PodRun,
			RolloutTimeout: updateRestartWait,
			// The gateway's own bound is wired here, as the restart bound is, so
			// every swap the installer builds carries it and none waits on a
			// default it did not choose.
			GatewayRolloutTimeout: gatewayRolloutTimeout,
			Sleep:                 deps.Sleep,
			Now:                   deps.Clock.Now,
			Out:                   out,
			readPruneManifest: func(commit string) ([]byte, error) {
				return git.NewGit(constants.RigBareRepoPath(filepath.Join(townRoot, "gastown"))).ShowFileBytesAtRev(commit, registryPruneManifestRelPath)
			},
		}
		return swap, swap, nil
	}
	swap, err := seams.ImageSwap(townRoot)
	if err != nil {
		return nil, nil, err
	}
	// The container daemon has no Deployment to ask, so its record is the pair it
	// runs.
	return swap, update.RecordedRunningPair{Ledger: update.FileImageLedger{Dir: update.Dir(townRoot)}}, nil
}

// loadUpdatePatrolConfig reads the daemon settings the installer's image-trim
// environment comes from. A town with no settings file runs with none; every
// other failure is returned rather than guessed at.
func loadUpdatePatrolConfig(townRoot string) (*config.DaemonPatrolConfig, error) {
	patrol, err := config.LoadDaemonPatrolConfig(config.DaemonPatrolConfigPath(townRoot))
	if errors.Is(err, config.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return patrol, nil
}

// realSeatProbeEnv supplies the seat probe's production readings: the rig
// registry, each rig's polecat worktrees, the town's session prefixes and the
// heartbeats the daemon reads.
func realSeatProbeEnv(townRoot string) seatProbeEnv {
	return seatProbeEnv{
		Rigs: func() ([]string, error) {
			return knownRigNames(townRoot)
		},
		Polecats: func(rig string) ([]string, error) {
			return polecatDirs(filepath.Join(townRoot, rig, "polecats"))
		},
		Prefix: func(rig string) string {
			return townRegistry().PrefixForRig(rig)
		},
		Heartbeat: heartbeatReader(townRoot),
	}
}

// updateClock is the real clock: every timestamp comes from time.Now.
type updateClock struct{}

func (updateClock) Now() time.Time { return time.Now() }

// updateSleep waits d, or less when ctx ends, and reports the context's error
// so a wait stops with an interrupted run.
func updateSleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// newUpdateRunID names the run with its start second and a short random
// suffix. A failed entropy read falls back to the process id, which still
// names the run uniquely enough for the lock message.
func newUpdateRunID() string {
	stamp := time.Now().UTC().Format(updateRunIDLayout)
	var suffix [updateRunIDSuffixBytes]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return fmt.Sprintf("%s-%d", stamp, os.Getpid())
	}
	return stamp + "-" + hex.EncodeToString(suffix[:])
}

// updateFiles is update.FileOps over the real file system: the dispatch hold
// the run may create, read and remove.
type updateFiles struct{}

func (updateFiles) Stat(path string) error {
	_, err := os.Stat(path)
	return err
}

func (updateFiles) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

func (updateFiles) CreateExclusive(path string, data []byte, mode os.FileMode) error {
	return createExclusiveFile(path, data, mode)
}

func (updateFiles) WriteFile(path string, data []byte, mode os.FileMode) error {
	return os.WriteFile(path, data, mode)
}

func (updateFiles) Remove(path string) error { return os.Remove(path) }

// updateMaintFiles is update.MaintFiles over the real file system: the
// archive-now request and result files the command writes and reads.
type updateMaintFiles struct{}

func (updateMaintFiles) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

func (updateMaintFiles) CreateExclusive(path string, data []byte, mode os.FileMode) error {
	return createExclusiveFile(path, data, mode)
}

func (updateMaintFiles) Remove(path string) error { return os.Remove(path) }

// exclusiveFile is the handle an exclusive create writes and closes. A test
// supplies a fake so each write and close failure is driven without a broken
// file system.
type exclusiveFile interface {
	Write([]byte) (int, error)
	Close() error
}

// exclusiveOpener opens path exclusively for writing.
type exclusiveOpener func(path string, flag int, mode os.FileMode) (exclusiveFile, error)

// createExclusiveFile creates path with data, refusing an existing file so two
// racing runs cannot both own it.
func createExclusiveFile(path string, data []byte, mode os.FileMode) error {
	return writeExclusive(osOpenExclusive, path, data, mode)
}

// osOpenExclusive is the real opener; O_EXCL makes the file system decide
// which of two racing runs owns the path.
func osOpenExclusive(path string, flag int, mode os.FileMode) (exclusiveFile, error) {
	return os.OpenFile(path, flag, mode)
}

// writeExclusive creates path through open and writes data to it. A write or
// close failure is returned with the close's error kept, since a failed close
// can hide a failed write.
func writeExclusive(open exclusiveOpener, path string, data []byte, mode os.FileMode) error {
	f, err := open(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		closeErr := f.Close()
		if closeErr != nil {
			return fmt.Errorf("write %s: %w (close file: %v)", path, err, closeErr)
		}
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}

type updateRollHoldSeams struct {
	FindTownRoot func() (string, error)
	Environ      func(string) string
}

// newUpdateRollHoldCmd builds `gt update hold`, or `gt update release` when release is true.
func newUpdateRollHoldCmd(seams updateRollHoldSeams, release bool) *cobra.Command {
	var reason string
	verb, short := "hold", "Set the roll hold that stops the update patrol on the town this command runs in, so run it where the daemon runs; the owner is BEADS_ACTOR, an empty owner or reason refuses without writing, and a second hold while one is set is refused."
	if release {
		verb, short = "release", "Lift the roll hold that stops the update patrol on the town this command runs in, so run it where the daemon runs; prints whether there was a hold."
	}
	c := &cobra.Command{Use: verb, Short: short, Args: cobra.NoArgs, SilenceUsage: true, RunE: func(cmd *cobra.Command, _ []string) error {
		root, err := seams.FindTownRoot()
		if err != nil {
			return fmt.Errorf("gt update %s: finding the town root: %w", verb, err)
		}
		if release {
			had, err := update.RemoveRollHold(root)
			if err != nil {
				return fmt.Errorf("gt update release: %w", err)
			}
			msg := "no roll hold was set"
			if had {
				msg = "roll hold released"
			}
			fmt.Fprintln(cmd.OutOrStdout(), msg)
			return nil
		}
		h := update.RollHold{Reason: reason, Owner: strings.TrimSpace(seams.Environ("BEADS_ACTOR")), Since: time.Now()}
		if err := update.WriteRollHold(root, h); err != nil {
			return fmt.Errorf("gt update hold: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "roll hold set by %s: %s\n", h.Owner, h.Reason)
		return nil
	}}
	if !release {
		c.Flags().StringVar(&reason, "reason", "", "Why the roll is held (required)")
	}
	return c
}
