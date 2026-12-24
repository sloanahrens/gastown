package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/deploy/k8s"
	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	forgejorunner "github.com/steveyegge/gastown/deploy/k8s/forgejo-runner"
	forgejoserver "github.com/steveyegge/gastown/deploy/k8s/forgejo-server"
	"github.com/steveyegge/gastown/deploy/k8s/sbx"
	"github.com/steveyegge/gastown/internal/k8spolicy"
	"github.com/steveyegge/gastown/internal/update"
)

// townClusterDriftCmd compares the live control cluster's Deployments with the
// ones the recorded flags render, without applying anything.
var townClusterDriftCmd = &cobra.Command{
	Use:   "drift",
	Short: "Report the live objects' differences from the render, ignoring image rolls",
	Long: `Render the daemon's Deployment, and the dashboard's, trackerd's and the bd
gateway's when the recorded flags name each, from the flags the last live render
recorded and the image values file. Render each runner's Deployment and its
ConfigMap from its checked-in values. The Services, the claims, the
ServiceAccount and the tracker backup CronJob are compared beside the
Deployments, each one the flags render. The people-eater objects are compared when the
flags name its image, its NetworkPolicies included; a NetworkPolicy the cluster refuses as
Forbidden is named as not compared until the read grant is applied by gt town cluster plan and apply. Read each live
object through kubectl and print every field the render names and the live object carries
differently.

An image roll is not a difference: the container images, the runner's included,
the polecat-image and restartedAt annotations, and the fields the API server
fills in are skipped, so a cluster in step prints nothing and exits 0. Each
difference prints one line naming its JSON path and a fingerprint of each side,
never either value, since a Deployment's spec or the runner's config.yml can
hold a secret, and the command exits 1.

When the recorded flags, the values file, a render or a live object cannot be
read, the command names what it could not read and exits 2, so a script can tell
that apart from a cluster that differs: an unread object is not one in step.

The admission policies and their bindings, and the update Job's Roles and
RoleBindings, are applied by hand, so no render names them. They are compared with
the documents embedded in this binary from deploy/k8s at the commit it was built
from, so a match means the live object equals the running build's file, not the
working tree's. Every other object the static manifests hold is compared the same
way, read by its kind's scope; a Secret is never read, and each one prints one
line saying it is not compared, since the cluster fills its data. A static object
the cluster does not hold is drift, and every field its document names prints as
absent with exit 1, since the compare exists to notice that the apply never made
it.

Nothing is applied and no file is written; the only cluster calls are the reads.
The flags come from the recorded file, so a live render must have run with
--record-flags first. For the control cluster, the first line on stderr names the
recorded-flags file the compare read and its modification time, before any difference.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return runClusterDrift(cmd.Context(), driftDepsFor(cmd.OutOrStdout(), clusterDrift))
	},
}

// clusterDriftFlags is what the drift command's flags set: the cluster the run
// compares and the form its reads take to reach kubectl.
type clusterDriftFlags struct {
	cluster string
	execVia string
}

var clusterDrift clusterDriftFlags

// registerClusterDriftFlags binds the drift command's flags to f, with their
// defaults: control for --cluster, and no --exec-via.
func registerClusterDriftFlags(cmd *cobra.Command, f *clusterDriftFlags) {
	cmd.Flags().StringVar(&f.cluster, "cluster", clusterControl,
		"the cluster the drift compare reads: "+clusterControl+", the default, or "+clusterSbx+" for the gt-sbx sandbox cluster")
	cmd.Flags().StringVar(&f.execVia, "exec-via", "",
		"the form the "+clusterSbx+" compare reads kubectl through: empty for a plain kubectl, or docker-exec:<context>:<container> for a sandbox node's kubectl; the "+clusterControl+" compare does not read through it")
}

func init() {
	registerClusterDriftFlags(townClusterDriftCmd, &clusterDrift)
	townClusterCmd.AddCommand(townClusterDriftCmd)
}

// driftDepsFor is the host's drift deps with the run's flags copied onto them.
func driftDepsFor(out io.Writer, f clusterDriftFlags) clusterDriftDeps {
	d := realClusterDriftDeps(out)
	d.cluster = f.cluster
	d.execVia = f.execVia
	return d
}

// clusterDriftDeps is what a drift run takes from the host: the render's own
// seams for the town, the values file and the manifests, the runners' render,
// the hand-applied objects' targets from the embedded documents, the
// embedded static set, the Forgejo server's manifest objects, the checked-in
// exceptions file and the run's clock, the kubectl runner that reads the live
// objects, and where it prints.
type clusterDriftDeps struct {
	render        clusterRenderDeps
	runner        func() ([]driftTarget, error)
	policyTargets func() ([]driftTarget, error)
	cronJobs      func() ([]driftTarget, error)
	staticObjects func() ([]k8s.StaticObject, error)
	forgejo       func() ([]map[string]any, error)
	exceptions    func() []byte
	now           func() time.Time
	kubectl       update.RunFunc
	out           io.Writer
	// notes takes the control compare's recorded-flags line; nil prints nothing.
	notes io.Writer
	// cluster is the cluster the run compares, empty or clusterControl for the
	// control cluster, and execVia the form the gt-sbx reads take to reach kubectl.
	cluster string
	execVia string
}

// handAppliedCronJobTargets builds the two hand-applied CronJobs' drift targets
// from their embedded documents (gt-bx9c02).
func handAppliedCronJobTargets() ([]driftTarget, error) {
	return cronJobDriftTargetsFrom(k8s.HandAppliedCronJobDocs())
}

// realClusterDriftDeps is the host's: the render's seams, the runner's render,
// the embedded documents' targets, the embedded static set, the embedded
// exceptions file, the run's clock, kubectl, and the command's output.
func realClusterDriftDeps(out io.Writer) clusterDriftDeps {
	return clusterDriftDeps{
		render:        realClusterRenderDeps(out),
		runner:        realRunnerDriftTargets,
		policyTargets: policyDriftTargets,
		cronJobs:      handAppliedCronJobTargets,
		staticObjects: k8s.Static,
		forgejo:       func() ([]map[string]any, error) { return forgejoObjectsFrom(k8s.ControlHostsYAML) },
		exceptions:    func() []byte { return k8s.DriftExceptionsYAML },
		now:           time.Now,
		kubectl:       realRunFunc(),
		out:           out,
		notes:         os.Stderr,
	}
}

// forgejoObjectsFrom is the Forgejo server's objects from a hosts file: the
// control plane host it names fills server.yaml's database value (gt-8l6jr4).
func forgejoObjectsFrom(hostsYAML []byte) ([]map[string]any, error) {
	host, err := k8spolicy.ControlPlaneHost(hostsYAML)
	if err != nil {
		return nil, fmt.Errorf("reading the control plane host for the Forgejo server: %w", err)
	}
	return forgejoserver.Objects(host)
}

// staticPolicyTargets is the hand-applied objects' targets through the seam. A
// deps value built without one fails the run instead of skipping them: a run
// that cannot read the embedded documents must not report a cluster in step.
func (d clusterDriftDeps) staticPolicyTargets() ([]driftTarget, error) {
	if d.policyTargets == nil {
		return nil, errors.New("no embedded admission and RBAC targets are wired, so the hand-applied objects cannot be compared")
	}
	return d.policyTargets()
}

// staticSet is the embedded static objects through the seam. A deps value built
// without one fails the run instead of skipping them: a run that cannot read the
// static set must not report a cluster in step.
func (d clusterDriftDeps) staticSet() ([]k8s.StaticObject, error) {
	if d.staticObjects == nil {
		return nil, errors.New("no embedded static objects are wired, so the static set cannot be compared")
	}
	return d.staticObjects()
}

// forgejoManifestObjects is the Forgejo objects through the seam: a deps value
// without one is an error, never a server silently left out of the compare.
func (d clusterDriftDeps) forgejoManifestObjects() ([]map[string]any, error) {
	if d.forgejo == nil {
		return nil, errors.New("no render of the Forgejo server's manifest objects is wired, so the server cannot be compared")
	}
	return d.forgejo()
}

// runnerTargets is both runners' targets through the seam. A deps value built
// without one fails the run instead of panicking on the call: a run that cannot
// render the runners must not report a cluster in step.
func (d clusterDriftDeps) runnerTargets() ([]driftTarget, error) {
	if d.runner == nil {
		return nil, errors.New("no render of the runners is wired, so they cannot be compared")
	}
	return d.runner()
}

// realRunnerDriftTargets is both runners' render: the control cluster's and the
// aux checked-in values, each built into the Deployment and the ConfigMap the
// compare reads, so the aux runner cannot drift unseen (gt-pkz70c, gt-xdutdk).
func realRunnerDriftTargets() ([]driftTarget, error) {
	return bothRunnersDriftTargets(forgejorunner.ControlValues, forgejorunner.AuxValues, forgejorunner.Build)
}

// bothRunnersDriftTargets builds both runners' targets from their values and the
// shared build; a refusal from either is an error, never a target list that
// silently skips a runner.
func bothRunnersDriftTargets(
	control, aux func() (forgejorunner.Values, error),
	build func(forgejorunner.Values) (forgejorunner.Manifests, error),
) ([]driftTarget, error) {
	targets, err := runnerDriftTargetsFrom(control, build)
	if err != nil {
		return nil, err
	}
	auxTargets, err := auxRunnerDriftTargetsFrom(aux, build)
	if err != nil {
		return nil, err
	}
	return append(targets, auxTargets...), nil
}

// auxRunnerDriftTargetsFrom builds the aux runner's targets from values and
// build. A values file it cannot decode, or a build that refuses, is an error
// naming the aux runner rather than a target list that silently skips it.
func auxRunnerDriftTargetsFrom(
	values func() (forgejorunner.Values, error),
	build func(forgejorunner.Values) (forgejorunner.Manifests, error),
) ([]driftTarget, error) {
	v, err := values()
	if err != nil {
		return nil, fmt.Errorf("reading the aux runner's values: %w", err)
	}
	m, err := build(v)
	if err != nil {
		return nil, fmt.Errorf("rendering the aux runner: %w", err)
	}
	return runnerDriftTargets(m), nil
}

// runnerDriftTargetsFrom builds the runner's targets from values and build. A
// values file it cannot decode, or a build that refuses, is an error rather than
// a target list that silently skips the runner.
func runnerDriftTargetsFrom(
	values func() (forgejorunner.Values, error),
	build func(forgejorunner.Values) (forgejorunner.Manifests, error),
) ([]driftTarget, error) {
	v, err := values()
	if err != nil {
		return nil, fmt.Errorf("reading the control cluster's runner values: %w", err)
	}
	m, err := build(v)
	if err != nil {
		return nil, fmt.Errorf("rendering the runner: %w", err)
	}
	return runnerDriftTargets(m), nil
}

// runnerDriftTargets is the two objects a runner render puts in the cluster: the
// Deployment that runs it and the ConfigMap that holds config.yml.
func runnerDriftTargets(m forgejorunner.Manifests) []driftTarget {
	return []driftTarget{
		{kind: "Deployment", resource: "deployment/" + m.Deployment.Metadata.Name, namespace: m.Deployment.Metadata.Namespace, object: m.Deployment},
		{kind: "ConfigMap", resource: "configmap/" + m.ConfigMap.Metadata.Name, namespace: m.ConfigMap.Metadata.Namespace, object: m.ConfigMap},
	}
}

// driftExitUnreadable is the status of a run that never compared: the recorded
// flags, the values file, the render or a live Deployment could not be read. It
// is 2 rather than 1 so a caller can tell an unreadable input from a cluster
// that is out of step.
const driftExitUnreadable = 2

// runClusterDrift compares each rendered object, the flags' Deployments and the
// runners' Deployments and ConfigMaps, with the live one, prints every
// difference, and returns a silent exit 1 when it found one. Every input it
// cannot read ends the run with driftExitUnreadable and an error naming what it
// could not read, never 0, since an unread object is not one in step.
func runClusterDrift(ctx context.Context, d clusterDriftDeps) error {
	err := compareDriftForCluster(ctx, d)
	if err == nil {
		return nil
	}
	// A difference is the answer, not a failure to read: it keeps its own code
	// and prints no error line.
	if _, ok := IsSilentExit(err); ok {
		return err
	}
	return &ExitCodeError{Code: driftExitUnreadable, Err: err}
}

// compareDriftForCluster routes the run to the compare of d.cluster before any
// input is read: the empty value and clusterControl run compareClusterDrift, and
// clusterSbx runs compareSbxClusterDrift. A --exec-via on the control arm is
// refused there, naming the flag and the cluster, since the control compare reads
// with the command's own kubectl and would ignore it. Any other name is refused,
// naming both clusters it knows, so a typo never reads the control cluster.
func compareDriftForCluster(ctx context.Context, d clusterDriftDeps) error {
	switch d.cluster {
	case "", clusterControl:
		// The flag selects how the gt-sbx compare reaches kubectl; the control
		// compare never reads through it, so a run that sets it would silently
		// compare in a form it did not ask for. Refuse it before any input.
		if d.execVia != "" {
			return fmt.Errorf("--exec-via %q is refused for the %s cluster: it is the %s compare's read form, and the %s compare reads with the command's own kubectl; nothing was read", d.execVia, clusterControl, clusterSbx, clusterControl)
		}
		return compareClusterDrift(ctx, d)
	case clusterSbx:
		return compareSbxClusterDrift(ctx, d)
	default:
		return fmt.Errorf("--cluster %q is not a cluster the drift compare knows: want %s, the default, or %s; nothing was read", d.cluster, clusterControl, clusterSbx)
	}
}

// compareClusterDrift is the run behind runClusterDrift: it returns raw errors,
// and runClusterDrift gives every one of them the unreadable exit status.
func compareClusterDrift(ctx context.Context, d clusterDriftDeps) error {
	// Read once, before any kubectl read: an expired entry refuses the run.
	if d.exceptions == nil || d.now == nil {
		return errors.New("the drift exceptions file and the run's clock are not both wired, so no difference can be judged")
	}
	exceptions, err := loadDriftExceptions(d.exceptions(), d.now())
	if err != nil {
		return fmt.Errorf("cannot read the drift exceptions to explain differences: %w", err)
	}
	root, err := d.render.findTown()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace, so the recorded render flags cannot be read: %w", err)
	}
	recordPath := renderFlagsPathIn(root)
	flags, ok, err := loadRenderFlags(recordPath)
	if err != nil {
		return err
	}
	if !ok {
		return noRenderRecordError{err: fmt.Errorf("no live render has recorded its flags at %s, so there is no render to compare the live Deployments with; run a live render with --record-flags first", recordPath)}
	}
	// Written before the first cluster read, so a stale record shows first (gt-fnuryn).
	if d.notes != nil && d.render.stat != nil {
		fmt.Fprintln(d.notes, recordedFlagsNote(recordPath, d.render.stat))
	}
	// The record is under the root the run already found, so the values assembly
	// takes the same root rather than a second lookup that could disagree with it.
	findTown := func() (string, error) { return root, nil }
	v, _, _, err := clusterRenderValues(d.render, flags, findTown)
	if err != nil {
		return err
	}
	m, err := d.render.build(v)
	if err != nil {
		return fmt.Errorf("cannot render the Deployments to compare: %w", err)
	}
	targets := []driftTarget{deploymentTarget(k8sdaemon.Name, m.Deployment)}
	// Build leaves the dashboard objects zero unless the flags render one, so a
	// cluster running no dashboard is never asked for one. The tracker and the bd
	// gateway follow the same rule.
	if m.DashboardDeployment.Kind != "" {
		targets = append(targets, deploymentTarget(k8sdaemon.DashboardName, m.DashboardDeployment))
	}
	if m.TrackerDeployment.Kind != "" {
		targets = append(targets, deploymentTarget(k8sdaemon.TrackerName, m.TrackerDeployment))
	}
	if m.BdGatewayDeployment.Kind != "" {
		targets = append(targets, deploymentTarget(k8sdaemon.BdGatewayName, m.BdGatewayDeployment))
	}
	// The runners are rendered from their checked-in values, so their targets
	// exist whether or not the recorded flags name them.
	runnerTargets, err := d.runnerTargets()
	if err != nil {
		return fmt.Errorf("cannot render the runners to compare: %w", err)
	}
	targets = append(targets, runnerTargets...)
	// The Services, the claims, the ServiceAccount and the backup CronJob follow
	// the Deployments: a render that names them has more than its workloads to
	// keep in step, and an unread one is not a cluster in step (gt-03u02a).
	targets = append(targets, renderedNamespacedTargets(m)...)
	// The admission policies and the update Job's RBAC are applied by hand, so
	// no render names them; the embedded documents are compared beside the
	// rendered objects (gt-aar839).
	staticTargets, err := d.staticPolicyTargets()
	if err != nil {
		return fmt.Errorf("cannot read the embedded admission and RBAC documents to compare: %w", err)
	}
	targets = append(targets, staticTargets...)
	// Every other static object is compared beside the policy rows' documents,
	// read by its kind's scope; a Secret builds no target and is named as not
	// compared instead (gt-w6g6ok).
	objects, err := d.staticSet()
	if err != nil {
		return fmt.Errorf("cannot read the embedded static set to compare: %w", err)
	}
	staticObjects, notCompared, err := staticObjectTargets(objects, policyTargetsCovered)
	if err != nil {
		return fmt.Errorf("cannot build the static objects' targets to compare: %w", err)
	}
	targets = append(targets, staticObjects...)
	// The people-eater objects the recorded image renders (gt-8j8584, gt-f9cloj).
	peTargets, err := peopleEaterDriftTargets(flags)
	if err != nil {
		return fmt.Errorf("cannot render the people-eater service to compare: %w", err)
	}
	targets = append(targets, peTargets...)
	if d.cronJobs == nil {
		return errors.New("no embedded CronJob targets are wired, so the hand-applied CronJobs cannot be compared")
	}
	cronJobs, err := d.cronJobs()
	if err != nil {
		return fmt.Errorf("cannot read the embedded CronJob documents to compare: %w", err)
	}
	targets = append(targets, cronJobs...)
	// A namespaced resource two or more targets carry prints with its namespace; a cluster-scoped one has none to add (gt-4005zg).
	counts := make(map[string]int, len(targets))
	for _, target := range targets {
		counts[target.resource]++
	}
	differed := false
	for _, target := range targets {
		lines, absent, err := target.differencesAndAbsence(ctx, d)
		// A read refused as Forbidden is named as not compared, not a difference (gt-f9cloj).
		var forbidden forbiddenRead
		if target.forbiddenLine != "" && errors.As(err, &forbidden) {
			notCompared = append(notCompared, target.forbiddenLine)
			continue
		}
		if err != nil {
			return err
		}
		// An absent object is every field absent, so no field path matches it; an
		// entry whose path is driftAbsentPath explains the whole absence instead,
		// and only while the object stays absent. Its lines print explained and
		// count as no difference; an absent object with no such entry stays drift.
		explainedAbsent := absent && driftAbsentExplained(target.exceptionObject(), exceptions)
		unexplained, explained := lines, []string(nil)
		switch {
		case explainedAbsent:
			unexplained, explained = nil, lines
		case !absent:
			unexplained, explained = filterExplained(lines, target.exceptionObject(), exceptions)
		}
		name := target.resource
		if counts[name] > 1 && target.namespace != "" {
			name += " (" + target.namespace + ")"
		}
		for _, line := range unexplained {
			fmt.Fprintf(d.out, "%s: %s\n", name, line)
		}
		for _, line := range explained {
			fmt.Fprintf(d.out, "%s: explained: %s\n", name, line)
		}
		differed = differed || (absent && !explainedAbsent) || len(unexplained) > 0
	}
	// The Forgejo server's objects are read beside the rest, with the exceptions
	// loaded above: a difference there is the same exit 1, and an object that
	// cannot be read ends the run as unreadable (gt-soum17).
	forgejoObjects, err := d.forgejoManifestObjects()
	if err != nil {
		return fmt.Errorf("cannot read the Forgejo server's manifest objects to compare: %w", err)
	}
	forgejoDiffered, err := compareForgejoDrift(ctx, d, forgejoObjects, exceptions)
	if err != nil {
		return err
	}
	differed = differed || forgejoDiffered
	// The not-compared lines print after every difference, and never count as
	// one: a Secret whose data the cluster fills is named, not drift.
	for _, line := range notCompared {
		fmt.Fprintln(d.out, line)
	}
	if differed {
		return NewSilentExit(1)
	}
	return nil
}

// noRenderRecordError is the compare's refusal when no live render has recorded
// its flags. It reads exactly as the refusal always has, and errors.Is finds
// update.ErrNoRenderRecord through it, so the update Job's hook can tell a
// missing record from any other compare error without the drift command's text
// changing.
type noRenderRecordError struct{ err error }

func (e noRenderRecordError) Error() string { return e.err.Error() }

func (e noRenderRecordError) Unwrap() error { return update.ErrNoRenderRecord }

// deploymentTarget is the drift target of a rendered Deployment: the resource
// kubectl reads it by, and the namespace it lives in.
func deploymentTarget(name string, deployment k8sdaemon.Deployment) driftTarget {
	return driftTarget{
		kind:      "Deployment",
		resource:  "deployment/" + name,
		namespace: deployment.Metadata.Namespace,
		object:    deployment,
	}
}

// peopleEaterDriftTargets is the claim, Services, Deployment, NetworkPolicies and
// funnel CronJob the recorded image renders, with absence as drift. A NetworkPolicy
// the cluster refuses as Forbidden is named as not compared (gt-8j8584, gt-f9cloj).
func peopleEaterDriftTargets(f clusterRenderFlags) ([]driftTarget, error) {
	if f.peopleEaterImage == "" {
		return nil, nil
	}
	namespace, docs, err := peopleEaterDocuments(f)
	if err != nil {
		return nil, err
	}
	var targets []driftTarget
	for _, doc := range docs {
		target := namespacedDriftTarget(doc.Kind, doc.Name, namespace, doc.Value)
		target.absentIsDrift = true
		if doc.Kind == "NetworkPolicy" {
			target.forbiddenLine = "NetworkPolicy/" + doc.Name + ": not compared: the read grant is not applied; run gt town cluster plan and apply (docs/guides/cluster-deploy.md, Plan)"
		}
		targets = append(targets, target)
	}
	return targets, nil
}

// driftTarget is one object a drift run compares: what kind it is, so a refusal
// names it, the resource kubectl reads it by, its namespace, whether it is
// cluster-scoped, whether the cluster not holding it is drift rather than an
// unreadable input, and the object the render or the embedded file produced for
// it.
type driftTarget struct {
	kind      string
	resource  string
	namespace string
	cluster   bool
	// absentIsDrift reports that a live object the cluster does not hold is a
	// difference to report, not an input that could not be read. A hand-applied
	// static object sets it; a rendered workload does not.
	absentIsDrift bool
	// forbiddenLine, when set, is the not-compared line a read the cluster refuses as
	// Forbidden prints in place of an error (gt-f9cloj).
	forbiddenLine string
	object        any

	extraDifferences func(rendered, live map[string]any) ([]string, error)
}

// differences is every rendered field of the target the live object carries
// differently, or the reason either side could not be read. A live object the
// cluster does not hold is every field absent when the target says absence is
// drift, and an unreadable input otherwise.
func (t driftTarget) differences(ctx context.Context, d clusterDriftDeps) ([]string, error) {
	lines, _, err := t.differencesAndAbsence(ctx, d)
	return lines, err
}

// differencesAndAbsence is differences with whether the cluster does not hold the object.
func (t driftTarget) differencesAndAbsence(ctx context.Context, d clusterDriftDeps) ([]string, bool, error) {
	rendered, err := decodeRenderedObject(d, t.object)
	if err != nil {
		return nil, false, fmt.Errorf("the rendered %s cannot be read back: %w", t.resource, err)
	}
	live, absent, err := readLiveObject(ctx, d, t.resource, t.namespace, t.cluster)
	if err != nil {
		return nil, false, err
	}
	if absent {
		if !t.absentIsDrift {
			return nil, false, fmt.Errorf("the cluster does not hold the %s, so it was not read", t.resource)
		}
		lines, err := objectAbsent(t.kind, rendered)
		return lines, true, err
	}
	lines, err := objectDrift(t.kind, rendered, live)
	if err == nil && t.extraDifferences != nil {
		extra, extraErr := t.extraDifferences(rendered, live)
		return append(lines, extra...), false, extraErr
	}
	return lines, false, err
}

func (t driftTarget) exceptionObject() string {
	_, name, _ := strings.Cut(t.resource, "/")
	return t.kind + "/" + t.namespace + "/" + name
}

// forbiddenRead is a read the cluster refused as Forbidden. It unwraps to its
// update.UnreadableError, so every caller that reads an unreadable input still does.
type forbiddenRead struct{ unreadable update.UnreadableError }

func (e forbiddenRead) Error() string { return e.unreadable.Error() }
func (e forbiddenRead) Unwrap() error { return e.unreadable }

// decodeRenderedObject decodes the rendered object to the field tree a live
// answer is compared in.
func decodeRenderedObject(d clusterDriftDeps, object any) (map[string]any, error) {
	var body bytes.Buffer
	if err := d.render.encode(&body, object); err != nil {
		return nil, err
	}
	var decoded map[string]any
	if err := yaml.Unmarshal(body.Bytes(), &decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}

// readLiveObject reads resource, such as deployment/daemon, through kubectl: from
// its namespace when the target is namespaced, with no namespace when it is
// cluster-scoped. A target that is namespaced with no namespace, or cluster-scoped
// with one, is refused rather than read against a namespace the target never
// named. The read passes --ignore-not-found, so an object the cluster does not
// hold is an empty answer with exit 0 and reports absent, while a read that
// failed still exits nonzero. An answer that is neither empty nor one JSON object
// is refused, since an unread object must not read as a cluster in step. The
// output stays out of the errors: a Deployment's spec can carry a value that is a
// secret. The render's builders validated its namespace as a DNS-1123 label, and
// the policy targets read the constant, so the namespace reaches kubectl as a
// name it cannot read as a flag.
func readLiveObject(ctx context.Context, d clusterDriftDeps, resource, namespace string, cluster bool) (map[string]any, bool, error) {
	var args []string
	switch {
	case cluster && namespace != "":
		return nil, false, fmt.Errorf("the cluster-scoped %s is named in namespace %q, so it was not read", resource, namespace)
	case !cluster && namespace == "":
		return nil, false, fmt.Errorf("the namespaced %s names no namespace, so it was not read", resource)
	case cluster:
		args = []string{"get", resource, "--ignore-not-found", "-o", "json"}
	default:
		args = []string{"get", resource, "-n", namespace, "--ignore-not-found", "-o", "json"}
	}
	out, exit, err := d.kubectl(ctx, "", nil, "kubectl", args...)
	if err != nil {
		return nil, false, update.UnreadableError{Resource: resource, Err: fmt.Errorf("reading the live %s: %w", resource, err)}
	}
	if exit != 0 {
		unreadable := update.UnreadableError{Resource: resource, Err: fmt.Errorf("the live %s could not be read: kubectl exited %d", resource, exit)}
		if strings.Contains(out, "(Forbidden)") {
			return nil, false, forbiddenRead{unreadable: unreadable}
		}
		return nil, false, unreadable
	}
	if strings.TrimSpace(out) == "" {
		return nil, true, nil
	}
	var live map[string]any
	if err := json.Unmarshal([]byte(out), &live); err != nil {
		return nil, false, fmt.Errorf("the live %s answer is not a JSON object: %w", resource, err)
	}
	return live, false, nil
}

// compareSbxClusterDrift renders the gt-sbx set from the sandbox paths the
// recorded render flags name, then compares it with the sandbox cluster through
// the read runner d.execVia builds. Its status is the compare's: nil for a
// cluster in step, a drift error for a difference, an unreadable one for a read
// that failed.
func compareSbxClusterDrift(ctx context.Context, d clusterDriftDeps) error {
	// A deps value built without the render seam or the read runner cannot
	// compare anything, so each is refused here, before any input is read: a
	// run that went on would render through a nil seam or read through a nil
	// runner.
	if d.render.renderSbx == nil {
		return errors.New("no gt-sbx set render is wired, so the sandbox compare cannot render the desired set; nothing was read")
	}
	if d.kubectl == nil {
		return errors.New("no kubectl read runner is wired, so the sandbox compare cannot read the cluster; nothing was read")
	}
	root, err := d.render.findTown()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace, so the recorded render flags cannot be read: %w", err)
	}
	// The gt-sbx render's own record, so the compare never reads the control one
	// the daemon's unattended control drift depends on.
	recordPath := renderFlagsSbxPathIn(root)
	flags, ok, err := loadRenderFlags(recordPath)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no live render has recorded its flags at %s, so there is no gt-sbx render to compare the sandbox cluster with; record one with gt town cluster render --cluster %s --record-flags; nothing was read", recordPath, clusterSbx)
	}
	// The record must be the gt-sbx render's: a control record names no sandbox
	// paths, so replaying it would render an empty set nothing can compare. It is
	// refused before the render and before any read.
	if flags.cluster != clusterSbx {
		return fmt.Errorf("the recorded render flags %s are for cluster %q, not %s, so there is no gt-sbx render to compare the sandbox cluster with; nothing was read", recordPath, flags.cluster, clusterSbx)
	}
	// Each sandbox path the gt-sbx render read is checked before the render: a
	// record missing one cannot render the set, so the compare refuses it rather
	// than rendering from an empty path.
	var missing []string
	for _, in := range []struct{ flag, value string }{
		{"--sbx-manifests", flags.sbxManifests},
		{"--sbx-chart", flags.sbxChart},
		{"--sbx-values", flags.sbxValues},
	} {
		if in.value == "" {
			missing = append(missing, in.flag)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the recorded render flags %s name no %s, so there is no gt-sbx set to compare the sandbox cluster with; nothing was read", recordPath, strings.Join(missing, ", "))
	}
	runner, err := clusterKubectl(d.execVia, "", d.kubectl)
	if err != nil {
		return err
	}
	// A form clusterKubectl accepted is either empty or the docker-exec form, so
	// a non-empty one is the interim path, and its header is printed before any read.
	if d.execVia != "" {
		fmt.Fprintln(d.out, ClusterExecViaInterimHeader)
	}
	set, err := d.render.renderSbx(ctx, sbx.Inputs{
		Read:             d.render.readFile,
		Run:              sbxHelmRunner(d.render.runHelm, ""),
		AgentSandboxPath: flags.sbxManifests,
		ChartDir:         flags.sbxChart,
		ValuesPath:       flags.sbxValues,
	})
	if err != nil {
		return fmt.Errorf("cannot render the gt-sbx desired set to compare: %w", err)
	}
	return compareSbxDrift(ctx, d, set, runner)
}
