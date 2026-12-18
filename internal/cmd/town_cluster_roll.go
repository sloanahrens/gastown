package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/runnerroll"
	"github.com/steveyegge/gastown/internal/update"
	"github.com/steveyegge/gastown/internal/workspace"
)

var townClusterRollCmd = &cobra.Command{
	Use:   "roll",
	Short: "Apply the daemon namespace's render, holding landings and waiting for runs",
	Long: `Preview the daemon namespace's render on the control cluster, the way a render
change reaches the cluster between rolls. Run it with --dry-run: it prints the
diff and applies nothing.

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
whether the pod is reachable for the landing hold.

Examples:
  gt town cluster roll --dry-run`,
	Args: cobra.NoArgs,
	RunE: runTownClusterRollCmd,
}

// The bounds the dry run prints for the roll's three waits. The flags that once
// set them are accepted and ignored: a real roll refuses before it waits.
const (
	clusterRollLandingBound = 10 * time.Minute
	clusterRollRunsBound    = 20 * time.Minute
	clusterRollRolloutBound = 10 * time.Minute
)

func init() {
	townClusterCmd.AddCommand(townClusterRollCmd)

	townClusterRollCmd.Flags().Duration("landing-wait", clusterRollLandingBound, "accepted and ignored; a real roll refuses")
	townClusterRollCmd.Flags().Duration("runs-wait", clusterRollRunsBound, "accepted and ignored; a real roll refuses")
	townClusterRollCmd.Flags().Duration("rollout-wait", clusterRollRolloutBound, "accepted and ignored; a real roll refuses")
	townClusterRollCmd.Flags().Bool("dry-run", false, "print the steps, their bounds and the diff lines; take no hold and apply nothing")
}

// runTownClusterRollCmd is what `gt town cluster roll` runs, in the town the
// working directory is in.
func runTownClusterRollCmd(cmd *cobra.Command, _ []string) error {
	return runTownClusterRollIn(cmd, workspace.FindFromCwdOrError, os.Getenv, productionPodExec)
}

// runTownClusterRollIn reads the roll's flags from cmd and runs the dry run in
// the town findTown names, with exec as the daemon pod's exec. A real roll refuses
// before the town is looked up, inside the daemon pod or outside it, since no
// control-cluster credential exists for it; a dry run there runs, prints that
// refusal as a note, and runs nothing in the pod.
func runTownClusterRollIn(cmd *cobra.Command, findTown func() (string, error), getenv func(string) string, exec podExec) error {
	// The wait flags are read so a malformed one is refused, but no wait runs.
	for _, name := range []string{"landing-wait", "runs-wait", "rollout-wait"} {
		if _, err := cmd.Flags().GetDuration(name); err != nil {
			return fmt.Errorf("reading --%s: %w", name, err)
		}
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
		fmt.Fprintf(cmd.OutOrStdout(), "a real roll refuses here, where %s is set: the way is gt town cluster plan, then gt town deployer request --kind apply\n", podEnv)
	}
	townRoot, err := findTown()
	if err != nil {
		return fmt.Errorf("finding the town root: %w", err)
	}
	deps := clusterRollDepsFor(townRoot, exec, cmd.OutOrStdout())
	if inPod {
		deps.podReach = nil
	}
	return runTownClusterRoll(deps)
}

// clusterRollDeps is what the cluster roll's dry run runs with: the applier, the
// pod reach check and the writer it prints to. The production command builds it
// with clusterRollDepsFor.
type clusterRollDeps struct {
	apply    *clusterRollApplier
	podReach func(ctx context.Context) error
	out      io.Writer
}

// clusterRollDepsFor is the dry run's deps: the applier over the render seams and
// kubectl, and the pod reach check run through exec.
func clusterRollDepsFor(townRoot string, exec podExec, out io.Writer) clusterRollDeps {
	// The command found the town already; the render takes that root rather than
	// searching for one again.
	render := realClusterRenderDeps(out)
	render.findTown = func() (string, error) { return townRoot, nil }
	return clusterRollDeps{
		apply: &clusterRollApplier{
			render:  render,
			kubectl: realRunFunc(),
			notes:   os.Stderr,
		},
		podReach: podReachCheck(newPodRunner(exec)),
		out:      out,
	}
}

// clusterRollStep names step n of the roll, with its bound where it has one. The
// dry run prints every step.
func clusterRollStep(n int) string {
	switch n {
	case 1:
		return fmt.Sprintf("take the landing hold (owner cluster-roll, reason %q)", runnerroll.RollPause)
	case 2:
		return fmt.Sprintf("wait for the landing pass in flight to end (bound %s)", clusterRollLandingBound)
	case 3:
		return fmt.Sprintf("wait for the gate and post-land runs to finish (bound %s)", clusterRollRunsBound)
	case 4:
		return fmt.Sprintf("apply the daemon namespace's objects, the bd gateway first, waiting for each Deployment's rollout (bound %s) and its Available condition before the next", clusterRollRolloutBound)
	default:
		return "release the landing hold"
	}
}

// rollContextFrom is the context a roll runs under: its signal source's, with
// the listening stopped after the first signal, so a second Ctrl-C takes the
// default action. A nil source runs the roll on a background context.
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

// runTownClusterRoll runs the dry run over the daemon namespace: it prints the pod
// reach note, the steps and the diff of the Deployments, and applies nothing. The
// render is built once, before the diff, so the diff reads the one render the
// roll would apply.
func runTownClusterRoll(d clusterRollDeps) (err error) {
	if d.out == nil {
		return errors.New("the roll has nowhere to print, so an operator could not see the steps it took")
	}
	if d.apply == nil {
		return errors.New("the roll has no applier, so it cannot compare the daemon namespace")
	}
	// Refuse before the reach check or the render: an applier missing a seam it
	// needs would otherwise fail halfway through.
	if err := d.apply.Wired(); err != nil {
		return err
	}
	ctx := context.Background()

	// A failed check is joined into whatever the dry run returns after it, so a
	// render or a compare error cannot hide it. When nothing else fails the dry run
	// still prints its steps and diff first.
	var reachErr error
	if d.podReach != nil {
		if reachErr = d.podReach(ctx); reachErr == nil {
			fmt.Fprintln(d.out, "the daemon pod is reachable for the landing hold")
		}
	}
	defer func() {
		if reachErr != nil {
			err = errors.Join(err, fmt.Errorf("a real roll could not take the landing hold: %w", reachErr))
		}
	}()

	m, err := d.apply.manifests()
	if err != nil {
		return err
	}
	target := &clusterRollTarget{applier: d.apply, manifests: m}
	fmt.Fprintf(d.out, "dry run: no hold is taken and nothing is applied; the %s is compared with the live cluster\n", target.Name())
	for n := 1; n <= 5; n++ {
		fmt.Fprintf(d.out, "step %d/5: %s\n", n, clusterRollStep(n))
	}
	lines, err := target.Diff(ctx)
	if err != nil {
		return fmt.Errorf("comparing the %s with the live cluster: %w", target.Name(), err)
	}
	if len(lines) == 0 {
		fmt.Fprintf(d.out, "no differences: %s\n", target.DiffMatch())
		return nil
	}
	fmt.Fprintln(d.out, target.DiffHeading())
	for _, line := range lines {
		fmt.Fprintln(d.out, line)
	}
	return nil
}

// clusterRollTarget is the daemon namespace as the dry run compares it: the one
// render the run built, so the steps and the diff cannot read different renders.
type clusterRollTarget struct {
	applier   *clusterRollApplier
	manifests k8sdaemon.Manifests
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
func (t *clusterRollTarget) Diff(ctx context.Context) ([]string, error) {
	return t.applier.compare(ctx, t.manifests)
}

// clusterRollApplier is the daemon namespace as the roll compares it: it renders
// from the recorded flags the way drift does, and reads the live Deployments.
type clusterRollApplier struct {
	// render builds the manifests from the recorded flags and the values file,
	// and encodes each object for kubectl's stdin.
	render clusterRenderDeps
	// kubectl is the cluster client every read goes through, so a test records them
	// and nothing reaches a cluster.
	kubectl update.RunFunc
	// notes takes the recorded-flags line and, when the flags' polecat image is
	// replaced, the line naming both references, printed before the render; nil
	// prints nothing, so a test that does not set it sees the roll's output
	// unchanged.
	notes io.Writer
}

// Name names the target in the roll's messages.
func (a clusterRollApplier) Name() string { return "daemon namespace" }

// Wired reports the seam the applier is missing. A dry run without one refuses
// before it reads the cluster rather than failing halfway through.
func (a clusterRollApplier) Wired() error {
	switch {
	case a.kubectl == nil:
		return errors.New("no cluster client is wired, so the roll cannot read the daemon namespace")
	case a.render.findTown == nil || a.render.build == nil || a.render.encode == nil:
		return errors.New("no render seams are wired, so the roll cannot build the manifests to compare")
	case a.render.containerEnv == nil || a.render.readFile == nil || a.render.lstat == nil || a.render.stat == nil:
		return errors.New("no render input seams are wired, so the roll cannot read the values the manifests are built from")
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

// manifests is the one render the dry run compares: the flags the last live
// render recorded with the image values' polecat image in place of the recorded
// one, the image values file and the secrets manifest, built the way drift builds
// them otherwise. A document the roll does not apply refuses the render here.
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
	// Written before the render, so a roll about to render from a stale record
	// shows which file it read and how old it was in its first line (gt-06mbjc).
	if a.notes != nil && a.render.stat != nil {
		fmt.Fprintln(a.notes, recordedFlagsNote(recordPath, a.render.stat))
	}
	// Resolved the way clusterRenderValues does; an empty recorded directory takes
	// the default.
	dir := flags.dir
	if strings.TrimSpace(dir) == "" {
		dir = filepath.Join(root, "gastown")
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

// compare is the drift compare over every rendered Deployment, in the render's
// order: one line per difference, each prefixed with the resource it describes.
func (a clusterRollApplier) compare(ctx context.Context, m k8sdaemon.Manifests) ([]string, error) {
	d := clusterDriftDeps{
		render:  clusterRenderDeps{encode: a.render.encode},
		kubectl: a.kubectl,
	}
	var lines []string
	for _, target := range clusterRollDeploymentTargets(m) {
		target.extraDifferences = rollImageDiffLines
		differences, err := target.differences(ctx, d)
		if err != nil {
			return nil, err
		}
		for _, line := range differences {
			lines = append(lines, target.resource+": "+line)
		}
	}
	return lines, nil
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
