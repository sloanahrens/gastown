package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/runnerroll"
	"github.com/steveyegge/gastown/internal/update"
	"github.com/steveyegge/gastown/internal/workspace"
)

// clusterRollOwner is the owner the cluster roll writes into the landing hold,
// apart from the gate runner roll's so a refused release names which roll took
// it.
const clusterRollOwner = "cluster-roll"

var townClusterRollCmd = &cobra.Command{
	Use:   "roll",
	Short: "Apply the daemon namespace's render, holding landings and waiting for runs",
	Long: `Apply the daemon namespace's render to the control cluster, the way a render
change reaches the cluster between rolls. A real roll refuses: no credential for
the control cluster exists on the Mac or in the daemon pod, since the admin entry
is gone. The path that works is gt town cluster plan, then gt town deployer
request --kind apply, which the operator approves; see docs/guides/cluster-deploy.md
(Plan, Apply).

The render is built the way drift builds its: from the flags the last live
render recorded and the image values file, so run gt town cluster render
--record-flags first. The roll applies the claims, the ServiceAccount and the
Services, then the bd gateway, the daemon, the dashboard and trackerd, waiting
for each Deployment's rollout and its Available condition before it applies the
next object. The gateway moves first and finishes first, so a gateway change
works with the previous daemon for one roll and the daemon with the previous
gateway; a Deployment that does not come back stops the roll with nothing
further applied. The Namespace and the Secret documents are not applied: the
namespace the recorded flags name must already exist, and Secrets stay
operator-created. A render that holds a static document, a Secret, an admission
policy or a Role among them, is refused by name before the hold is taken.

Before the hold is taken the roll compares the rendered Deployments with the
live ones and prints every difference. Only the Deployments are compared: a
change to a Service, a claim, the ServiceAccount or the tracker backup CronJob
alone is not a difference this command sees, and those kinds are applied only
beside a Deployment that differs. A cluster whose Deployments already match is
never restarted: the roll says so and exits 0 without taking the hold. An input
it cannot read stops it there too, since an unread object is not one in step.
--dry-run prints the steps, their bounds and the diff lines, and takes no hold
and writes nothing.

Before the first apply the roll prints the kubectl rollout undo command for
every Deployment that changes, with the revision the live Deployment records
read from the cluster then; a changed Deployment that records no revision stops
the roll before anything is applied. The roll prints those commands and never
runs one, so an operator can undo by hand with only kubectl and a kubeconfig,
which works while the daemon is down.

The hold is released on every exit path, SIGINT and SIGTERM included, so a
failed apply, rollout or Ready wait releases it and exits non-zero.

A real roll refuses, everywhere, before it looks the town up, takes
the landing hold or runs kubectl. Plan the change with gt town cluster plan,
then request a deployer apply with gt town deployer request --kind apply, which
the operator approves: that path waits for each rollout and Available condition
the way this roll does, with a ledger and a rollback. --dry-run takes no hold
and writes nothing. A dry run outside a pod runs true in the daemon pod and says
if a real roll can take the landing hold.

Examples:
  gt town cluster roll --dry-run`,
	Args: cobra.NoArgs,
	RunE: runTownClusterRollCmd,
}

func init() {
	townClusterCmd.AddCommand(townClusterRollCmd)

	townClusterRollCmd.Flags().Duration("landing-wait", 10*time.Minute, "longest wait for the landing pass in flight to end")
	townClusterRollCmd.Flags().Duration("runs-wait", 20*time.Minute, "longest wait for the gate and post-land runs to finish")
	townClusterRollCmd.Flags().Duration("rollout-wait", 10*time.Minute, "longest wait for each Deployment's rollout to complete")
	townClusterRollCmd.Flags().Bool("dry-run", false, "print the steps, their bounds and the diff lines; take no hold and apply nothing")
}

// runTownClusterRollCmd is what `gt town cluster roll` runs, in the town the
// working directory is in.
func runTownClusterRollCmd(cmd *cobra.Command, _ []string) error {
	return runTownClusterRollIn(cmd, workspace.FindFromCwdOrError, os.Getenv, productionPodExec)
}

// runTownClusterRollIn reads the roll's flags from cmd and runs the roll in the
// town findTown names, with exec as the daemon pod's exec. A real roll refuses
// before the town is looked up, inside the daemon pod or outside it, since no
// control-cluster credential exists for it; a dry run there runs, prints that
// refusal as a note, and runs nothing in the pod.
func runTownClusterRollIn(cmd *cobra.Command, findTown func() (string, error), getenv func(string) string, exec podExec) error {
	landingWait, err := cmd.Flags().GetDuration("landing-wait")
	if err != nil {
		return fmt.Errorf("reading --landing-wait: %w", err)
	}
	runsWait, err := cmd.Flags().GetDuration("runs-wait")
	if err != nil {
		return fmt.Errorf("reading --runs-wait: %w", err)
	}
	rolloutWait, err := cmd.Flags().GetDuration("rollout-wait")
	if err != nil {
		return fmt.Errorf("reading --rollout-wait: %w", err)
	}
	dryRun, err := cmd.Flags().GetBool("dry-run")
	if err != nil {
		return fmt.Errorf("reading --dry-run: %w", err)
	}
	if !dryRun {
		return fmt.Errorf("gt town cluster roll refuses a real roll: no credential for the control cluster exists on the Mac or in the daemon pod, so the roll cannot apply the render or take the landing hold. Plan the change with gt town cluster plan, then run gt town deployer request --kind apply and apply it once the operator's approval clears it; see docs/guides/cluster-deploy.md (Plan, Apply). --dry-run prints the steps and the diff without a credential")
	}
	inPod := getenv(podEnv) != ""
	if inPod {
		fmt.Fprintf(cmd.OutOrStdout(), "a real roll refuses here, where %s is set: run ./gt town cluster roll on the Mac\n", podEnv)
	}
	townRoot, err := findTown()
	if err != nil {
		return fmt.Errorf("finding the town root: %w", err)
	}
	deps := clusterRollDepsFor(townRoot, exec, productionRunsSeam(), cmd.OutOrStdout(), landingWait, runsWait, rolloutWait, dryRun)
	if inPod {
		deps.podReach = nil
	}
	return runTownClusterRoll(deps)
}

// clusterRollDeps is what the cluster roll runs with: the applier, the landing
// hold and its path, the two waits' reads, the clock they poll on, the signal
// source, the bounds and the flags. The production command builds it with
// clusterRollDepsFor.
type clusterRollDeps struct {
	err         error
	apply       *clusterRollApplier
	store       runnerroll.HoldStore
	holdPath    string
	landing     func(ctx context.Context) (pause string, passes int, known bool, err error)
	runs        func(ctx context.Context) ([]runnerroll.WorkflowRun, error)
	podReach    func(ctx context.Context) error
	clock       runnerroll.Clock
	now         func() time.Time
	signals     rollSignals
	landingWait time.Duration
	runsWait    time.Duration
	rolloutWait time.Duration
	dryRun      bool
	out         io.Writer
	// podReadFile reads path in the daemon pod; nil reads nothing.
	podReadFile func(ctx context.Context, path string) ([]byte, error)
}

// clusterRollDepsFor is the production roll's deps: the applier over the render
// seams and kubectl, the landing hold's store and landing health read in the pod
// run through exec, and the run list over the seam's rig repos. A store or run
// list that cannot be built is carried in err: a real roll refuses on it before
// the hold, and a dry run does not.
func clusterRollDepsFor(townRoot string, exec podExec, seam runnerRollRunsSeam, out io.Writer, landingWait, runsWait, rolloutWait time.Duration, dryRun bool) clusterRollDeps {
	// The command found the town already; the render takes that root rather than
	// searching for one again that the hold path and the render could disagree on.
	render := realClusterRenderDeps(out)
	render.findTown = func() (string, error) { return townRoot, nil }
	store, storeErr := podHoldStore(townRoot, exec)
	runs, runsErr := runnerRollRunsRead(townRoot, seam)
	if runsErr != nil {
		// A run list that cannot be built still returns its reason, never a clean read.
		runs = func(context.Context) ([]runnerroll.WorkflowRun, error) { return nil, runsErr }
	}
	return clusterRollDeps{
		err: errors.Join(storeErr, runsErr),
		apply: &clusterRollApplier{
			render:      render,
			kubectl:     realRunFunc(),
			rolloutWait: rolloutWait,
			out:         out,
			notes:       os.Stderr,
		},
		store:       store,
		holdPath:    filepath.Join(townRoot, runnerroll.LandingHoldName),
		landing:     podLandingRead(townRoot, newPodRunner(exec)),
		runs:        runs,
		podReach:    podReachCheck(newPodRunner(exec)),
		podReadFile: podFileRead(exec),
		clock:       wallRollClock{},
		now:         time.Now,
		signals:     liveRollSignals,
		landingWait: landingWait,
		runsWait:    runsWait,
		rolloutWait: rolloutWait,
		dryRun:      dryRun,
		out:         out,
	}
}

// step names step n of the roll, with its bound where it has one. The dry run
// and a real run print the same text.
func (d clusterRollDeps) step(n int) string {
	switch n {
	case 1:
		return fmt.Sprintf("take the landing hold (owner %s, reason %q)", clusterRollOwner, runnerroll.RollPause)
	case 2:
		return fmt.Sprintf("wait for the landing pass in flight to end (bound %s)", d.landingWait)
	case 3:
		return fmt.Sprintf("wait for the gate and post-land runs to finish (bound %s)", d.runsWait)
	case 4:
		return fmt.Sprintf("apply the daemon namespace's objects, the bd gateway first, waiting for each Deployment's rollout (bound %s) and its Available condition before the next", d.rolloutWait)
	default:
		return "release the landing hold"
	}
}

// rollContext is the context the cluster roll runs under: the shared signal
// rule's, which a dry run may run without since it takes no hold and only reads.
func (d clusterRollDeps) rollContext() (context.Context, context.CancelFunc) {
	return rollContextFrom(d.signals)
}

// rollContextFrom is the context a roll runs under: its signal source's, with
// the listening stopped after the first signal, so a second Ctrl-C takes the
// default action. A dry run may have no source, since it takes no hold and only
// reads; a real roll refuses that before it starts.
func rollContextFrom(signals rollSignals) (context.Context, context.CancelFunc) {
	if signals == nil {
		return context.Background(), func() {}
	}
	ctx, stop := signals()
	// The first signal cancels the roll. Stop listening on that signal once it
	// does, so a second Ctrl-C takes the default action and ends the process.
	unregister := context.AfterFunc(ctx, stop)
	return ctx, func() {
		// True means the callback never ran, so this call is the one that stops.
		if unregister() {
			stop()
		}
	}
}

// podReachBound bounds the pod check. The check only advises, so a dry run must
// not hang on a cluster that does not answer.
const podReachBound = 30 * time.Second

// podReachCheck runs true in the daemon pod through run, bounded to podReachBound.
func podReachCheck(run runnerroll.Runner) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, podReachBound)
		defer cancel()
		_, err := run(ctx, []string{"true"}, nil)
		return err
	}
}

// imageValuesReadWait bounds the pod read of the image values file before the
// hold, so a wedged kubectl exec cannot hold the roll there.
const imageValuesReadWait = 30 * time.Second

// podFileRead reads a path in the daemon pod through exec, bounded to
// imageValuesReadWait.
func podFileRead(exec podExec) func(ctx context.Context, path string) ([]byte, error) {
	run := newPodRunner(exec)
	return func(ctx context.Context, path string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, imageValuesReadWait)
		defer cancel()
		return run(ctx, []string{"cat", "--", path}, nil)
	}
}

// checkSeams refuses a real roll whose hold or waits are not wired, before it
// reads the cluster: a roll that cannot take the hold must not diff anything.
func (d clusterRollDeps) checkSeams() error {
	if d.err != nil {
		return fmt.Errorf("the roll cannot be set up: %w", d.err)
	}
	var missing []string
	if d.store == nil {
		missing = append(missing, "the landing hold store")
	}
	if d.landing == nil {
		missing = append(missing, "the landing health read")
	}
	if d.runs == nil {
		missing = append(missing, "the run list")
	}
	if len(missing) > 0 {
		return fmt.Errorf("a real roll needs %s, and this command does not wire %s yet; --dry-run needs neither", strings.Join(missing, ", "), them(len(missing)))
	}
	return nil
}

// them is "it" for one thing and "them" for more, so the refusal reads as one
// sentence whatever is missing.
func them(n int) string {
	if n == 1 {
		return "it"
	}
	return "them"
}

// checkImageValues refuses a real roll whose image values file at path differs
// from the daemon pod's copy at the same path, or that either side cannot read:
// the Mac's copy is not kept current, so a roll from it would render an older
// image. The render reaches it through clusterRollApplier.checkValues.
func (d clusterRollDeps) checkImageValues(ctx context.Context, path string) error {
	local, err := d.apply.render.readFile(path)
	if err != nil {
		return fmt.Errorf("reading the image values file %s: %w", path, err)
	}
	pod, err := d.podReadFile(ctx, path)
	if err != nil {
		return fmt.Errorf("reading the image values file %s in the daemon pod: %w", path, err)
	}
	if !bytes.Equal(local, pod) {
		return fmt.Errorf("the image values file %s differs from the daemon pod's copy, which holds the town's current images, so the roll would render an older image than the town runs: copy the pod's file over the local one", path)
	}
	return nil
}

// checkRecordFlags compares the recorded render flags file at path with the
// daemon pod's copy. A difference prints one line naming the file and the roll
// goes on: a deliberate record-live --replace differs on purpose (gt-0l0ocf).
// A read that fails on either side is an error naming the file (gt-qs0xab).
func (d clusterRollDeps) checkRecordFlags(ctx context.Context, path string) error {
	local, err := d.apply.render.readFile(path)
	if err != nil {
		return fmt.Errorf("reading the recorded render flags %s: %w", path, err)
	}
	pod, err := d.podReadFile(ctx, path)
	if err != nil {
		return fmt.Errorf("reading the recorded render flags %s in the daemon pod: %w", path, err)
	}
	if !bytes.Equal(local, pod) && d.apply.notes != nil {
		fmt.Fprintf(d.apply.notes, "the recorded render flags %s differ from the daemon pod's copy: a deliberate record-live --replace on the Mac differs on purpose, so the roll renders the local flags\n", path)
	}
	return nil
}

// runTownClusterRoll runs the roll over the daemon namespace: runnerroll.Run
// owns the steps, and this supplies the namespace's applier, its step names and
// its target. The render is built once, before the hold, and compared with the
// live cluster, so an empty diff never restarts a clean cluster, a refused
// render never takes the hold, and the applied set is the one that was compared.
func runTownClusterRoll(d clusterRollDeps) (err error) {
	if d.out == nil {
		return errors.New("the roll has nowhere to print, so an operator could not see the steps it took")
	}
	if d.apply == nil {
		return errors.New("the roll has no applier, so it cannot apply the daemon namespace")
	}
	// Refuse before the hold: an applier missing a seam it needs would otherwise
	// fail halfway through.
	if err := d.apply.Wired(); err != nil {
		return err
	}
	if !d.dryRun {
		// A roll with no signal source cannot stop on Ctrl-C, and the hold it took
		// would outlive the process.
		if d.signals == nil {
			return errors.New("the roll has no signal source, so an interrupted roll could not stop listening")
		}
		if err := d.checkSeams(); err != nil {
			return err
		}
	}
	ctx, stop := d.rollContext()
	defer stop()

	// A failed check is joined into whatever the dry run returns after it, so a
	// render, a refused document or a compare error cannot hide it. When nothing
	// else fails the dry run still prints its steps and diff first.
	var reachErr error
	if d.dryRun && d.podReach != nil {
		if reachErr = d.podReach(ctx); reachErr == nil {
			fmt.Fprintln(d.out, "the daemon pod is reachable for the landing hold")
		}
	}
	defer func() {
		if reachErr != nil {
			err = errors.Join(err, fmt.Errorf("a real roll could not take the landing hold: %w", reachErr))
		}
	}()

	// A real roll checks the image values file against the daemon pod's as the
	// render reads it, before the hold: rendering from a stale local copy would
	// apply an older image than the town runs (gt-t6sb8j). It compares the
	// recorded render flags the same way. The checks go on the applier's own
	// copy, so the caller's applier is left as it was.
	if !d.dryRun && d.podReadFile != nil {
		apply := *d.apply
		apply.checkValues = func(path string) error {
			return d.checkImageValues(ctx, path)
		}
		apply.checkFlags = func(path string) error { return d.checkRecordFlags(ctx, path) }
		d.apply = &apply
	}
	// Render once, before the hold: the diff, the apply and the ready wait read
	// this render, so a file that changes under the roll cannot make the decision
	// and the applied set disagree. A document the roll does not apply refuses
	// here, before the hold is taken.
	m, err := d.apply.manifests()
	if err != nil {
		return err
	}
	target := &clusterRollTarget{applier: d.apply, manifests: m}

	if !d.dryRun {
		lines, err := target.Diff(ctx)
		if err != nil {
			return fmt.Errorf("comparing the %s with the live cluster: %w", d.apply.Name(), err)
		}
		if len(lines) == 0 {
			fmt.Fprintf(d.out, "no differences: %s; no hold was taken and nothing was applied\n", target.DiffMatch())
			return nil
		}
		fmt.Fprintln(d.out, target.DiffHeading())
		for _, line := range lines {
			fmt.Fprintln(d.out, line)
		}
	}
	deps := runnerroll.RollDeps{
		Store:    d.store,
		HoldPath: d.holdPath,
		Owner:    clusterRollOwner,
		Reason:   runnerroll.RollPause,
		Landing:  d.landing,
		Runs:     d.runs,
		Clock:    d.clock,
		Now:      d.now,
		Out:      d.out,
	}
	opts := runnerroll.RollOptions{
		LandingWait: d.landingWait,
		RunsWait:    d.runsWait,
		DryRun:      d.dryRun,
		Step:        d.step,
	}
	return runnerroll.Run(ctx, deps, target, opts)
}

// clusterRollTarget is the daemon namespace as runnerroll.Run's target: the one
// render the run built, so the diff, the apply and the waits cannot read
// different renders, and the Deployments the diff found changed so the apply
// prints their undo lines.
type clusterRollTarget struct {
	applier   *clusterRollApplier
	manifests k8sdaemon.Manifests
	// changed is the Deployments the compare found differing, in the roll's
	// order. Diff records them, and Apply reads their recorded revisions before
	// the first apply.
	changed []driftTarget
}

// Name names the target in the roll's messages.
func (t *clusterRollTarget) Name() string { return t.applier.Name() }

// DiffMatch is the line the roll prints when the compare finds nothing. Only the
// rendered Deployments are compared, so the line names the Deployments and never
// the namespace or the manifests.
func (t *clusterRollTarget) DiffMatch() string {
	return "the live Deployments match the rendered Deployments"
}

// DiffHeading introduces the lines where the Deployments differ.
func (t *clusterRollTarget) DiffHeading() string {
	return "the live Deployments differ from the rendered Deployments:"
}

// Diff is the drift compare's lines for every rendered Deployment, each prefixed
// with the resource it describes, or none when the live objects match the render.
// It records which Deployments differ, since Apply prints an undo line for each.
func (t *clusterRollTarget) Diff(ctx context.Context) ([]string, error) {
	compare, err := t.applier.compare(ctx, t.manifests)
	if err != nil {
		return nil, err
	}
	t.changed = compare.changed
	return compare.lines, nil
}

// Apply writes the apply set through the cluster client, waiting for each
// Deployment before the next object, so a gateway that does not come back stops
// the roll before the daemon behind it is replaced. An apply or a wait that
// fails returns an error, so the roll stops and leaves the caller to release the
// hold.
func (t *clusterRollTarget) Apply(ctx context.Context) error {
	return t.applier.apply(ctx, t.manifests, t.changed)
}

// WaitReady has nothing left to wait for: Apply waits for each Deployment's
// rollout and Available condition before it applies the next object, so the roll
// reaches this step with the namespace already ready.
func (t *clusterRollTarget) WaitReady(context.Context) error { return nil }

// clusterRollApplier is the daemon namespace as the roll applies it: it
// renders from the recorded flags the way drift does, applies the workload
// kinds, and waits for each rendered Deployment.
type clusterRollApplier struct {
	// render builds the manifests from the recorded flags and the values file,
	// and encodes each object for kubectl's stdin.
	render clusterRenderDeps
	// kubectl is the cluster client every read and write goes through, so a test
	// records them and nothing reaches a cluster.
	kubectl update.RunFunc
	// rolloutWait bounds each Deployment's rollout status wait.
	rolloutWait time.Duration
	out         io.Writer
	// notes takes the recorded-flags line and, when the flags' polecat image is
	// replaced, the line naming both references, printed before the hold; nil
	// prints nothing, so a test that does not set it sees the roll's output
	// unchanged.
	notes io.Writer
	// checkValues, when set, checks the image values file at path before the
	// render reads it, and its error refuses the render. A real roll sets it to
	// compare the file with the daemon pod's copy; a dry run leaves it nil.
	checkValues func(path string) error
	// checkFlags, when set, compares the recorded render flags file at path with
	// the daemon pod's copy: a difference is noted and the roll goes on, a failed
	// read refuses.
	checkFlags func(path string) error
}

// Name names the target in the roll's messages.
func (a clusterRollApplier) Name() string { return "daemon namespace" }

// Wired reports the seam the applier is missing. A roll without one refuses
// before it takes the landing hold rather than failing halfway through.
func (a clusterRollApplier) Wired() error {
	switch {
	case a.kubectl == nil:
		return errors.New("no cluster client is wired, so the roll cannot read or apply the daemon namespace")
	case a.render.findTown == nil || a.render.build == nil || a.render.encode == nil:
		return errors.New("no render seams are wired, so the roll cannot build the manifests to apply")
	case a.render.containerEnv == nil || a.render.readFile == nil || a.render.lstat == nil || a.render.stat == nil:
		return errors.New("no render input seams are wired, so the roll cannot read the values the manifests are built from")
	case a.rolloutWait <= 0:
		return fmt.Errorf("the rollout wait must be longer than zero, not %s", a.rolloutWait)
	}
	return nil
}

// recordedPolecatImage replaces a recorded polecat reference with the image values file's under dir (gt-3rpebl, gt-gjv3rh) and returns the roll's note.
func recordedPolecatImage(recorded, dir string) (polecat, note string, err error) {
	if recorded == "" {
		return "", "", nil
	}
	pair, ok, err := imagevalues.LoadIn(dir)
	if err != nil {
		return "", "", fmt.Errorf("the recorded flags name the polecat image %s, but the image values under %s cannot be read: %w", recorded, dir, err)
	}
	if !ok {
		return "", "", fmt.Errorf("the recorded flags name the polecat image %s, but %s holds no image pair to read one from: run gt update images first", recorded, imagevalues.PathIn(dir))
	}
	if pair.Polecat == recorded {
		return recorded, "", nil
	}
	return pair.Polecat, fmt.Sprintf("the recorded flags name the polecat image %s, and the image values name %s: the roll renders the image values' reference\n", recorded, pair.Polecat), nil
}

// manifests is the one render the run applies: the flags the last live render
// recorded with the image values' polecat image in place of the recorded one,
// the image values file and the secrets manifest, built the way drift builds
// them otherwise. runTownClusterRoll calls it once and passes the result to the
// diff, the apply and the ready wait. A document the roll does not apply refuses
// the render here, before the hold is taken.
func (a clusterRollApplier) manifests() (k8sdaemon.Manifests, error) {
	root, err := a.render.findTown()
	if err != nil {
		return k8sdaemon.Manifests{}, fmt.Errorf("not in a Gas Town workspace, so the recorded render flags cannot be read: %w", err)
	}
	recordPath := renderFlagsPathIn(root)
	flags, ok, err := loadRenderFlags(recordPath)
	if err != nil {
		return k8sdaemon.Manifests{}, err
	}
	if !ok {
		return k8sdaemon.Manifests{}, fmt.Errorf("no live render has recorded its flags at %s, so there is no render to apply; run a live render with --record-flags first", recordPath)
	}
	// Written before the hold, so a roll about to render from a stale record
	// shows which file it read and how old it was in its first line (gt-06mbjc).
	if a.notes != nil && a.render.stat != nil {
		fmt.Fprintln(a.notes, recordedFlagsNote(recordPath, a.render.stat))
	}
	// Resolved the way clusterRenderValues does, so the pre-hold pod check reads
	// the file the render reads; an empty recorded directory takes the default.
	dir := flags.dir
	if strings.TrimSpace(dir) == "" {
		dir = filepath.Join(root, "gastown")
	}
	// The check runs whether or not a polecat image is recorded: the render takes
	// the daemon and bd images from this file too, so a stale copy is refused
	// either way. A dry run sets no check.
	if a.checkValues != nil {
		if err := a.checkValues(imagevalues.PathIn(dir)); err != nil {
			return k8sdaemon.Manifests{}, err
		}
	}
	// With the pod reader the values check uses, compare the recorded flags with
	// the pod's copy: a difference is noted and the roll goes on, a failed read
	// refuses before the hold (gt-qs0xab).
	if a.checkFlags != nil {
		if err := a.checkFlags(recordPath); err != nil {
			return k8sdaemon.Manifests{}, err
		}
	}
	polecat, note, err := recordedPolecatImage(flags.polecatImage, dir)
	if err != nil {
		return k8sdaemon.Manifests{}, err
	}
	if note != "" && a.notes != nil {
		fmt.Fprintf(a.notes, "%s", note)
	}
	flags.polecatImage = polecat
	// The record is under the root this function just found, so the values
	// assembly takes that same root rather than a second lookup.
	findTown := func() (string, error) { return root, nil }
	v, _, _, err := clusterRenderValues(a.render, flags, findTown)
	if err != nil {
		return k8sdaemon.Manifests{}, err
	}
	m, err := a.render.build(v)
	if err != nil {
		return k8sdaemon.Manifests{}, fmt.Errorf("cannot render the daemon namespace's manifests: %w", err)
	}
	if err := refuseUnappliedDocuments(m); err != nil {
		return k8sdaemon.Manifests{}, err
	}
	return m, nil
}

// refuseUnappliedDocuments refuses a render that holds a static document, naming
// the first by kind and name. The static set can hold a Secret, an admission
// policy, a Role or another control-cluster document; those are applied by hand
// or by the deployer plan, never by a roll.
func refuseUnappliedDocuments(m k8sdaemon.Manifests) error {
	if len(m.Static) == 0 {
		return nil
	}
	object := m.Static[0]
	if object.Kind == "" || object.Name == "" {
		return errors.New("the render holds a static document that names no kind and no name, so the roll cannot name what it refuses; nothing was applied")
	}
	return fmt.Errorf("the render holds the static document %s %q, which the roll does not apply: a Secret, an admission policy, a Role or any other static document is applied by hand or by the deployer plan, and nothing was applied", object.Kind, object.Name)
}

// clusterRollDeploymentTargets is the rendered Deployments in the render's
// order: the daemon's always, the others only when their flags rendered one.
func clusterRollDeploymentTargets(m k8sdaemon.Manifests) []driftTarget {
	targets := []driftTarget{deploymentTarget(m.Deployment.Metadata.Name, m.Deployment)}
	for _, deployment := range []k8sdaemon.Deployment{m.DashboardDeployment, m.TrackerDeployment, m.BdGatewayDeployment} {
		// Build leaves a Deployment zero unless its flags rendered one, so a zero
		// object is one that was not rendered and is not waited for.
		if deployment.Kind != "" {
			targets = append(targets, deploymentTarget(deployment.Metadata.Name, deployment))
		}
	}
	return targets
}

// clusterApplyObject is one document the roll applies: its kind, its name and
// the object the render produced for it.
type clusterApplyObject struct {
	kind   string
	name   string
	object any
}

// daemonRollOrder is the apply set in the order the roll applies it: the claims,
// the ServiceAccount, the Services, the bd gateway, the daemon, the dashboard,
// trackerd and the tracker-backup CronJob. The gateway leads the Deployments
// because the roll waits for each one before it applies the next, so the
// gateway is ready before the daemon it fronts is replaced; a gateway change and
// a daemon change each then work with the other's previous version for one roll
// (the order gt-x3ddys adopts for phase W). The Namespace is left out (the roll
// applies into the namespace the recorded flags name), and so are the Secret
// documents and the role bindings, which stay operator-created or belong to the
// deployer plan.
func daemonRollOrder(m k8sdaemon.Manifests) []clusterApplyObject {
	var objects []clusterApplyObject
	add := func(kind, name string, object any) {
		objects = append(objects, clusterApplyObject{kind: kind, name: name, object: object})
	}
	for _, claim := range []*k8sdaemon.PersistentVolumeClaim{
		&m.TownStateClaim,
		&m.LandingWorkClaim,
		m.DoltBackupClaim,
		claimIfSet(m.TrackerBackupClaim),
		claimIfSet(m.BdGatewayClaim),
		claimIfSet(m.BdGatewayLogClaim),
	} {
		// A host path replaces the dolt-backup claim, so a nil claim is one that
		// was not rendered and is not applied.
		if claim != nil {
			add("persistentvolumeclaim", claim.Metadata.Name, *claim)
		}
	}
	add("serviceaccount", m.ServiceAccount.Metadata.Name, m.ServiceAccount)
	for _, service := range []k8sdaemon.Service{
		m.ForgejoService,
		m.DashboardService,
		m.TrackerService,
		m.BdGatewayService,
		m.BdGatewayPushService,
	} {
		if service.Kind != "" {
			add("service", service.Metadata.Name, service)
		}
	}
	for _, deployment := range []k8sdaemon.Deployment{
		m.BdGatewayDeployment,
		m.Deployment,
		m.DashboardDeployment,
		m.TrackerDeployment,
	} {
		if deployment.Kind != "" {
			add("deployment", deployment.Metadata.Name, deployment)
		}
	}
	if m.TrackerBackupCronJob.Kind != "" {
		add("cronjob", m.TrackerBackupCronJob.Metadata.Name, m.TrackerBackupCronJob)
	}
	return objects
}

// claimIfSet is c as a pointer, or nil when the render did not write it, so the
// apply set skips a claim that was not rendered.
func claimIfSet(c k8sdaemon.PersistentVolumeClaim) *k8sdaemon.PersistentVolumeClaim {
	if c.Kind == "" {
		return nil
	}
	return &c
}

// clusterRollCompare is the roll's compare: the drift lines, each prefixed with
// the resource it describes, and the Deployments whose live objects differ from
// the render, the ones whose undo lines the apply prints.
type clusterRollCompare struct {
	lines   []string
	changed []driftTarget
}

// compare is the drift compare over every rendered Deployment, in the render's
// order, and the ones that differ.
func (a clusterRollApplier) compare(ctx context.Context, m k8sdaemon.Manifests) (clusterRollCompare, error) {
	d := clusterDriftDeps{
		render:  clusterRenderDeps{encode: a.render.encode},
		kubectl: a.kubectl,
	}
	var compare clusterRollCompare
	for _, target := range clusterRollDeploymentTargets(m) {
		target.extraDifferences = rollImageDiffLines
		differences, err := target.differences(ctx, d)
		if err != nil {
			return clusterRollCompare{}, err
		}
		for _, line := range differences {
			compare.lines = append(compare.lines, target.resource+": "+line)
		}
		if len(differences) > 0 {
			compare.changed = append(compare.changed, target)
		}
	}
	return compare, nil
}

// rollImageDiffLines is one line per container image and per polecat annotation
// the live Deployment carries differently; a missing container adds none, since drift reports it.
func rollImageDiffLines(rendered, live map[string]any) ([]string, error) {
	renderedImages, renderedImagesErr := planContainerImages(rendered)
	renderedPolecat, renderedPolecatErr := planPolecatImage(rendered)
	liveImages, liveImagesErr := planContainerImages(live)
	livePolecat, livePolecatErr := planPolecatImage(live)
	if err := errors.Join(renderedImagesErr, renderedPolecatErr, liveImagesErr, livePolecatErr); err != nil {
		return nil, err
	}
	var lines []string
	for key, image := range renderedImages {
		if liveImage, ok := liveImages[key]; ok && liveImage != image {
			lines = append(lines, fmt.Sprintf("container image %s: live %q, rendered %q", key, liveImage, image))
		}
	}
	if renderedPolecat != livePolecat {
		lines = append(lines, fmt.Sprintf("annotation %s: live %q, rendered %q", k8sdaemon.PolecatImageAnnotation, livePolecat, renderedPolecat))
	}
	slices.Sort(lines)
	return lines, nil
}

// apply prints the undo line of every Deployment that changes, read from the
// live Deployment before anything is applied, then applies the render's objects
// in daemonRollOrder, waiting for each Deployment's rollout and Available
// condition before it applies the next. A revision it cannot read, an apply and
// a Deployment that does not come back each stop the roll with nothing further
// applied, and the caller releases the hold.
func (a clusterRollApplier) apply(ctx context.Context, m k8sdaemon.Manifests, changed []driftTarget) error {
	if err := a.printRollbackLines(ctx, m, changed); err != nil {
		return err
	}
	for _, object := range daemonRollOrder(m) {
		if err := a.applyObject(ctx, object); err != nil {
			return err
		}
		deployment, ok := object.object.(k8sdaemon.Deployment)
		if !ok {
			// A claim, the ServiceAccount, a Service or the CronJob has nothing to
			// roll out, so the next object follows at once.
			continue
		}
		resource := "deployment/" + deployment.Metadata.Name
		if err := waitDeploymentRollout(ctx, a.kubectl, a.out, deployment.Metadata.Namespace, resource, a.rolloutWait); err != nil {
			fmt.Fprintf(a.out, "stopping: %s did not come back, so no further object is applied\n", resource)
			return err
		}
	}
	return nil
}

// deploymentRevisionJSONPath reads the revision the live Deployment records, the
// number a rollout undo names. jsonpath reads a key's dot as a path separator, so
// the annotation's key is escaped.
const deploymentRevisionJSONPath = `jsonpath={.metadata.annotations.deployment\.kubernetes\.io/revision}`

// printRollbackLines prints the command that undoes each Deployment that will
// change, in the roll's own order, with the revision the live Deployment records
// now. Every revision is read before the first apply, so a missing one stops the
// roll with nothing applied, and the lines are printed before the roll can fail:
// a roll stopped at a gateway that does not come back still leaves the operator a
// command that needs only kubectl and a kubeconfig, which works while the daemon
// is down. The roll prints the commands and never runs one.
func (a clusterRollApplier) printRollbackLines(ctx context.Context, m k8sdaemon.Manifests, changed []driftTarget) error {
	differing := make(map[string]bool, len(changed))
	for _, target := range changed {
		differing[target.resource] = true
	}
	var lines []string
	for _, object := range daemonRollOrder(m) {
		deployment, ok := object.object.(k8sdaemon.Deployment)
		if !ok || !differing["deployment/"+deployment.Metadata.Name] {
			continue
		}
		revision, err := liveDeploymentRevision(ctx, a.kubectl, deployment.Metadata.Namespace, deployment.Metadata.Name)
		if err != nil {
			return err
		}
		lines = append(lines, fmt.Sprintf("kubectl rollout undo deployment/%s -n %s --to-revision=%s", deployment.Metadata.Name, deployment.Metadata.Namespace, revision))
	}
	if len(lines) == 0 {
		return nil
	}
	fmt.Fprintln(a.out, "the roll never rolls back by itself; to undo each Deployment it changes, run:")
	for _, line := range lines {
		fmt.Fprintln(a.out, line)
	}
	return nil
}

// liveDeploymentRevision reads the revision the live Deployment records. An
// unset revision, or one that is not a positive number, stops the roll before
// any apply: the command the operator would copy names no revision that exists.
// The value stays out of the errors, since an annotation is a value the operator
// wrote.
func liveDeploymentRevision(ctx context.Context, kubectl update.RunFunc, namespace, name string) (string, error) {
	resource := "deployment/" + name
	out, exit, err := kubectl(ctx, "", nil, "kubectl", "get", "deployment", name, "-n", namespace, "-o", deploymentRevisionJSONPath)
	if err != nil {
		return "", fmt.Errorf("reading the recorded revision of %s: %w", resource, err)
	}
	if exit != 0 {
		return "", fmt.Errorf("reading the recorded revision of %s: kubectl exited %d", resource, exit)
	}
	revision := strings.TrimSpace(out)
	if revision == "" {
		return "", fmt.Errorf("%s records no revision, so its undo command would name none: deployment.kubernetes.io/revision is unset; nothing was applied", resource)
	}
	n, convErr := strconv.Atoi(revision)
	if convErr != nil || n < 1 {
		return "", fmt.Errorf("%s records a revision that is not a positive number, so its undo command would name none; nothing was applied", resource)
	}
	return strconv.Itoa(n), nil
}

// applyObject encodes one manifest and hands it to kubectl on stdin. The error
// names the object and kubectl's exit status, never its output, since a
// manifest's fields can hold a value that is a secret.
func (a clusterRollApplier) applyObject(ctx context.Context, object clusterApplyObject) error {
	var body bytes.Buffer
	if err := a.render.encode(&body, object.object); err != nil {
		return fmt.Errorf("building the %s %s: %w", object.kind, object.name, err)
	}
	fmt.Fprintf(a.out, "applying %s/%s\n", object.kind, object.name)
	_, exit, err := a.kubectl(withRunStdin(ctx, body.Bytes()), "", nil, "kubectl", "apply", "-f", "-")
	if err != nil {
		return fmt.Errorf("applying the %s %s: %w", object.kind, object.name, err)
	}
	if exit != 0 {
		return fmt.Errorf("applying the %s %s: kubectl exited %d", object.kind, object.name, exit)
	}
	return nil
}
