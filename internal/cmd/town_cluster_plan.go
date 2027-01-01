package cmd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/deploy/k8s"
	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/update"
)

// planFileName is the record a plan writes beside its files, last: the full id
// and each file's name and SHA-256 in apply order. Its presence means the plan is
// whole; a plan that failed before it was written leaves none.
const planFileName = "plan.json"

// planRevisionAnnotation is the annotation the Deployment controller stamps with a
// Deployment's revision number.
const planRevisionAnnotation = "deployment.kubernetes.io/revision"

// planRecord is what plan.json holds: the cluster the plan is for, the full plan
// id, the operator's landing-hold statement when the plan changes the daemon pod
// template, and every file the id names, in the order the plan applies them.
// Apply's --cluster gate refuses a record whose cluster is not the flag's.
type planRecord struct {
	Cluster         string               `json:"cluster"`
	ID              string               `json:"id"`
	DaemonHold      string               `json:"daemon_hold,omitempty"`
	DeferredSecrets []planDeferredSecret `json:"deferred_secrets,omitempty"`
	Files           []planRecordFile     `json:"files"`
}

type planDeferredSecret struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// planPhaseStatic and planPhaseWorkloads name a plan's two phases, in the order
// they apply: P holds the control-cluster objects the policy certificate applies
// (the static set and the render's admission, RBAC, priority class and Namespace
// documents), W the workloads.
const (
	planPhaseStatic    = "P"
	planPhaseWorkloads = "W"
)

// planRecordFile is one file of a plan record: its name, its phase (P or W), the
// hex SHA-256 of its bytes, and the output of its server-side dry run. A rendered
// Deployment also records the revision the cluster holds for it, as the annotation
// reads, and the object's resourceVersion, beside that hash. A rendered StatefulSet
// records the revision its ControllerRevision names, and no resourceVersion. One
// the cluster does not hold is marked absent with neither. The dry-run output is
// recorded only for a run that passed or was deferred to phase P
// (DryRunDeferred): a failed dry run ends the plan before plan.json is written.
type planRecordFile struct {
	Name            string `json:"name"`
	Phase           string `json:"phase"`
	SHA256          string `json:"sha256"`
	Revision        string `json:"revision,omitempty"`
	ResourceVersion string `json:"resourceVersion,omitempty"`
	Absent          bool   `json:"absent,omitempty"`
	ServerSide      bool   `json:"server_side,omitempty"`
	DryRun          string `json:"dry_run"`
	Change          string `json:"change"`
	DryRunDeferred  bool   `json:"dry_run_deferred,omitempty"`
	// ImageChanges holds the added and removed image lines of the file's diff.
	ImageChanges []string `json:"image_changes,omitempty"`
	// ResourceChanges holds the added and removed resource quantity lines of the file's diff.
	ResourceChanges []string `json:"resource_changes,omitempty"`
}

// planFlags holds the plan's own flags: policyKubeconfig is phase P's (the
// deployer-policy certificate), applyKubeconfig phase W's (the deployer-apply one),
// and cluster is the cluster the plan is for (empty or control for the control
// cluster, gt-sbx for the sandbox), whose sbx inputs a control plan refuses.
// daemonHold is the operator's statement that the landing hold is on and no
// landing is in flight, naming who took it; with it a changed daemon pod
// template is planned, without it the plan refuses. applyGrants is the set
// planApplyGrants reads from the plan's deployer-apply Role; nil defers no dry run.
// It is a pointer so planFlags stays comparable.
type planFlags struct {
	policyKubeconfig string
	applyKubeconfig  string
	cluster          string
	daemonHold       string
	sbx              planSbxInputs
	applyGrants      *planGrantSet
}

// planGrantSet holds the rendered bodies and namespace planApplyGrants reads. The plan
// reads them only when a failed dry run may defer to phase P, so a plan whose dry runs
// all pass makes no read.
type planGrantSet struct {
	bodies    [][]byte
	namespace string
}

// read returns the grants planApplyGrants finds in the bodies.
func (p *planGrantSet) read() (map[string]bool, error) {
	return planApplyGrants(p.bodies, p.namespace)
}

// planSbxInputs are the gt-sbx render's inputs, which stand in for the recorded
// flags a control plan replays.
type planSbxInputs struct {
	manifests, chart, values, helm string
}

// phaseKubeconfig is the kubeconfig a phase reads: phase P's is
// --policy-kubeconfig and phase W's --apply-kubeconfig; no other phase exists.
// A phase whose flag is missing is refused naming the flag, since the command
// hard-codes no identity and reads no operator login or default kubeconfig. A
// phase with no files is never asked, so it needs none.
func phaseKubeconfig(phase string, f planFlags) (string, error) {
	flag, kubeconfig := "--policy-kubeconfig", f.policyKubeconfig
	switch phase {
	case planPhaseStatic:
	case planPhaseWorkloads:
		flag, kubeconfig = "--apply-kubeconfig", f.applyKubeconfig
	default:
		return "", fmt.Errorf("gt town cluster plan: %q is not a plan phase, so it has no kubeconfig", phase)
	}
	if kubeconfig == "" {
		return "", fmt.Errorf("gt town cluster plan: phase %s has files but no %s, and the plan takes no other cluster identity", phase, flag)
	}
	return kubeconfig, nil
}

// planDryRunResult is one file's server-side dry run and why it failed, if it did.
// Created reports whether the dry run printed the created verb for any object.
// Deferred reports that the dry run failed and planDeferDryRun let it wait for phase
// P, so Output is the deferral's text and Change is spec.
// Images holds the image lines of the file's diff, empty when no diff was read.
// Resources holds the resource quantity lines of the file's diff, empty when no
// diff was read.
// Kubeconfig is the file's phase kubeconfig the dry run ran under.
type planDryRunResult struct {
	Name       string
	Output     string
	Kubeconfig string
	Change     planChange
	Images     []string
	Resources  []string
	Created    bool
	Deferred   bool
	Err        error
}

// planDryRuns sends every file to the cluster as `kubectl apply --dry-run=server`
// under the kubeconfig phaseKubeconfig gives its phase, returning one result per
// file. Kubeconfigs that are not paths, and phases without one, refuse before any
// file is sent; a failed dry run is that file's result, not an error,
// unless planDeferDryRun defers it to phase P.
// A server_side file adds --server-side after --dry-run=server.
func planDryRuns(ctx context.Context, kube update.RunFunc, dir string, files []planRecordFile, kubeconfigs planFlags) ([]planDryRunResult, error) {
	byPhase := map[string]string{}
	for _, file := range files {
		if _, ok := byPhase[file.Phase]; !ok {
			kubeconfig, err := phaseKubeconfig(file.Phase, kubeconfigs)
			if err != nil {
				return nil, err
			}
			if err := checkClusterKubeconfig(kubeconfig); err != nil {
				return nil, err
			}
			byPhase[file.Phase] = kubeconfig
		}
	}
	results := make([]planDryRunResult, 0, len(files))
	for _, file := range files {
		args := []string{"--kubeconfig", byPhase[file.Phase], "apply", "--dry-run=server"}
		if file.ServerSide {
			args = append(args, "--server-side")
		}
		out, exit, err := kube(ctx, "", nil, "kubectl", append(args, "-f", filepath.Join(dir, file.Name))...)
		result := planDryRunResult{Name: file.Name, Output: out, Kubeconfig: byPhase[file.Phase]}
		switch {
		case err != nil:
			result.Err = fmt.Errorf("gt town cluster plan: the server-side dry run of %s could not run: %w", file.Name, err)
		case exit != 0:
			var grants map[string]bool
			if kubeconfigs.applyGrants != nil {
				var grantsErr error
				if grants, grantsErr = kubeconfigs.applyGrants.read(); grantsErr != nil {
					result.Err = fmt.Errorf("gt town cluster plan: %w", grantsErr)
					break
				}
			}
			text, deferred, deferErr := planDeferDryRun(ctx, kube, byPhase[file.Phase], dir, file, grants)
			switch {
			case deferErr != nil:
				result.Err = deferErr
			case deferred:
				result.Output, result.Change, result.Created, result.Deferred = text, planChangeSpec, true, true
			default:
				result.Err = fmt.Errorf("gt town cluster plan: the server-side dry run of %s failed: kubectl exited %d%s", file.Name, exit, planDryRunOutputSuffix(out))
			}
		default:
			result.Change, result.Created, result.Images, result.Resources, result.Err = planDryRunChange(ctx, kube, byPhase[file.Phase], dir, file.Name, out)
		}
		results = append(results, result)
	}
	return results, nil
}

// planDryRunOutputMax bounds the kubectl output a failed dry run puts in its error.
const planDryRunOutputMax = 400

// planDryRunOutputSuffix is the error text a failed dry run appends to its exit
// code: ": " and kubectl's output, trimmed, on one line and cut to planDryRunOutputMax
// bytes on a rune boundary, cut as trimJSONForError cuts but with no "...". Empty
// output appends nothing.
func planDryRunOutputSuffix(out string) string {
	s := strings.ReplaceAll(strings.TrimSpace(out), "\n", "; ")
	if s == "" {
		return ""
	}
	if len(s) > planDryRunOutputMax {
		// A byte slice through a multibyte rune leaves invalid UTF-8 in the error.
		cut := planDryRunOutputMax
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return ": " + s
}

// planDryRunChange names a passing dry run's class and whether any line was
// created, from the verbs kubectl printed.
// kubectl prints one line per object, `<kind>/<name> <verb>`, optionally followed by
// " (server dry run)", so the verb is the word after the name and a resource named
// like a verb is read as a name, never as its verb. A configured file is diffed once
// for the file under the same kubeconfig, since only the diff tells spec from
// annotation churn; created is spec and unchanged is none, and the file takes the
// worst class over its lines (spec over annotation-only over none). A line of any
// other form, or with a verb the plan does not know, fails the file without echoing
// the output, so no class is recorded that was not derived. A `Warning: `
// line, such as kubectl's for an object with no last-applied annotation, names no verb
// and is skipped; it stays in the recorded output. A serverside-applied
// line reads as created. Beside the class and created it returns the added and
// removed image lines of a configured file's diff (planImageChanges), and the
// added and removed resource quantity lines (planResourceChanges), and none for a
// file whose diff was not read.
func planDryRunChange(ctx context.Context, kube update.RunFunc, kubeconfig, dir, name, out string) (planChange, bool, []string, []string, error) {
	worst := planChange("")
	created, differs := false, false
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "Warning: ") {
			continue
		}
		fields := strings.Fields(strings.TrimSuffix(line, " (server dry run)"))
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 || !strings.Contains(fields[0], "/") {
			return "", false, nil, nil, fmt.Errorf("gt town cluster plan: the server-side dry run of %s printed no verb the plan knows, so it names no change class", name)
		}
		switch fields[1] {
		case "configured":
			differs = true
		case "created", "serverside-applied":
			created = true
			worst = worsePlanChange(worst, planChangeSpec)
		case "unchanged":
			worst = worsePlanChange(worst, planChangeNone)
		default:
			return "", false, nil, nil, fmt.Errorf("gt town cluster plan: the server-side dry run of %s printed no verb the plan knows, so it names no change class", name)
		}
	}
	var images, resources []string
	if differs {
		diff, exit, err := kube(ctx, "", nil, "kubectl", "--kubeconfig", kubeconfig, "diff", "-f", filepath.Join(dir, name))
		var change planChange
		if err == nil {
			change, err = classifyDiff(exit, diff)
			if err == nil && exit == 1 {
				images = planImageChanges(diff)
				resources = planResourceChanges(diff)
			}
		}
		if err != nil {
			return "", false, nil, nil, fmt.Errorf("gt town cluster plan: the server-side diff of %s failed: %w", name, err)
		}
		worst = worsePlanChange(worst, change)
	}
	if worst == "" {
		return "", false, nil, nil, fmt.Errorf("gt town cluster plan: the server-side dry run of %s printed no verb the plan knows, so it names no change class", name)
	}
	return worst, created, images, resources, nil
}

// worsePlanChange is the graver of two classes, none below annotation-only below
// spec, so a file that holds several lines takes its worst.
func worsePlanChange(a, b planChange) planChange {
	if planChangeRank(b) > planChangeRank(a) {
		return b
	}
	return a
}

// planChangeRank orders the classes by how much a reviewer must look; the zero
// class ranks below none so any named class wins over it.
func planChangeRank(change planChange) int {
	switch change {
	case planChangeSpec:
		return 2
	case planChangeAnnotation:
		return 1
	case planChangeNone:
		return 0
	}
	return -1
}

// planRecordedFlags is the render flags a plan replays: the flags the last live
// render recorded under the town, with the static control-cluster set included
// and the plan's own --out directory in place of the recorded one. It returns
// the town root beside them, so the caller reads and writes under the same town.
//
// Each refusal returns no flags: a plan with no record, or with a record it
// cannot read, writes nothing rather than a plan built on guessed defaults.
// It is unexported and called by the plan command in the next bead of this
// chain; nothing else calls it yet.
func planRecordedFlags(findTown func() (string, error), out string) (clusterRenderFlags, string, error) {
	root, err := findTown()
	if err != nil {
		return clusterRenderFlags{}, "", fmt.Errorf("gt town cluster plan: town not found: %w", err)
	}
	path := renderFlagsPathIn(root)
	rec, ok, err := loadRenderFlags(path)
	if err != nil {
		return clusterRenderFlags{}, "", fmt.Errorf("gt town cluster plan: %w", err)
	}
	if !ok {
		return clusterRenderFlags{}, "", fmt.Errorf("gt town cluster plan: no render has recorded its flags at %s; run a live gt town cluster render with --record-flags first, and no plan was written", path)
	}
	rec.includeStatic = true
	rec.out = out
	return rec, root, nil
}

// townClusterPlanCmd renders the desired set into --out and prints its plan id,
// so a shape change can be reviewed before it is applied.
var townClusterPlanCmd = &cobra.Command{
	Use:   "plan",
	Short: "Render the desired set into a directory and print its plan id",
	Long: `Render the desired set into --out from the flags the last live render recorded,
with --include-static, and print the short form of the plan's id. Nothing is
applied. The plan reads the cluster's Deployments, the static objects and its own
admission, RBAC, priority class and Namespace documents with get only and writes
nothing to any cluster, and sends each file as a server-side dry run. A file the
dry run reports configured also goes to kubectl diff, and the dry run and the
diff both write nothing. A Secret is compared on the fields its document
declares and never on its data, which the cluster fills. After the phases, the
plan prints, in the drift command's form, the compare's lines for the
Deployments and the documents that differ from the live cluster. Each planned
Deployment is kept on the live images the cluster runs, and one line per kept
image prints before the differences. A StatefulSet and the ControllerRevision
its status.updateRevision names are read with get only, the same way.

Only --out is written: unlike a replay of the recorded flags, the plan does not
settle the town's running values file, which a live render writes. Last, the
plan writes plan.json into --out with the full id, each file's name, phase,
SHA-256, server-side dry-run output, change class, any image lines and resource
quantity lines its diff shows,
and the revision the cluster holds for each Deployment and StatefulSet, a StatefulSet's being its
ControllerRevision's number; one the cluster does not hold is recorded absent,
with no revision. A dry run that fails for any file ends the plan non-zero,
and no plan.json is written. A plan holding a Secret document deploy/k8s
does not review is refused the same way, since Secrets stay operator-created.
A plan whose only differences are container image digests and the
gastown.dev/polecat-image annotation is refused, naming the gt-update Job
(Role gt-update) that rolls an image, unless the dry run reports a listed file
that is not a Deployment created: a plan that creates an object is not refused
as an image roll; revisit that refusal after the first five deployer applies.
A plan whose daemon Deployment's pod template changes is refused, since that
restarts the daemon with no landing hold, unless --daemon-landing-hold carries
the operator's statement that the landing hold is on and no landing is in
flight, naming who took it; the plan then records the statement in plan.json,
which the apply cannot check.
A phase P file is listed only when a document
other than the static Secret or a ServiceAccount differs from the cluster's,
and then the id names it too; a document of a phase P kind the render
writes itself is phase P and compared the way a static object is. A static
ServiceAccount in the render's namespace is phase W, whose certificate
writes ServiceAccounts there; one in another namespace is left out of plan.json,
the id, the phase counts and the dry runs, as a rendered Secret or Pod is. The
plan prints one line per omitted object saying it is not planned and is applied
by hand. The plan then prints one not planned: line for each StaticExcluded file, with its owner and reason. A Secret or ServiceAccount outside the render's namespace is not read. A
plan that fails before that leaves no plan.json.

Each phase takes its kubeconfig from its own flag: phase P --policy-kubeconfig,
the deployer-policy certificate, and phase W --apply-kubeconfig, the
deployer-apply certificate; the plan hard-codes no phase identity. A phase with
files whose flag is missing is refused, naming the flag. The command does not
run inside the daemon pod.

--cluster gt-sbx plans the sandbox set from --sbx-manifests, --sbx-chart,
--sbx-values and --helm instead of the recorded flags. Its cluster-scoped objects
are phase P and its namespaced ones phase W, each read under its phase's
kubeconfig; plan.json names the cluster, and the id names it too, so a gt-sbx
plan and a control plan never share an id. Secrets stay operator-created and a
gt-sbx set holding one is refused.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return runTownClusterPlan(cmd.Context(), realClusterRenderDeps(io.Discard), realRunFunc(), cmd.OutOrStdout(), clusterPlanOut, clusterPlanKubeconfigs, atomicfile.WriteJSON)
	},
}

var (
	clusterPlanOut         string
	clusterPlanKubeconfigs planFlags
)

func init() {
	townClusterPlanCmd.Flags().StringVar(&clusterPlanOut, "out", "",
		"the directory the rendered files are written to; it must be empty or absent (required)")
	townClusterPlanCmd.Flags().StringVar(&clusterPlanKubeconfigs.policyKubeconfig, "policy-kubeconfig", "",
		"phase P's kubeconfig, the deployer-policy certificate's: required when phase P has files")
	townClusterPlanCmd.Flags().StringVar(&clusterPlanKubeconfigs.applyKubeconfig, "apply-kubeconfig", "",
		"phase W's kubeconfig, the deployer-apply certificate's: required when phase W has files")
	townClusterPlanCmd.Flags().StringVar(&clusterPlanKubeconfigs.cluster, "cluster", clusterControl,
		"the cluster the plan is for: "+clusterControl+", the default, or "+clusterSbx)
	townClusterPlanCmd.Flags().StringVar(&clusterPlanKubeconfigs.daemonHold, "daemon-landing-hold", "",
		"the operator's statement that the landing hold is on and no landing is in flight, naming who took it; with it a changed daemon pod template is planned, without it the plan refuses")
	townClusterPlanCmd.Flags().StringVar(&clusterPlanKubeconfigs.sbx.manifests, "sbx-manifests", "",
		"the pinned agent-sandbox manifest; for --cluster "+clusterSbx+" only")
	townClusterPlanCmd.Flags().StringVar(&clusterPlanKubeconfigs.sbx.chart, "sbx-chart", "",
		"the pulled chart directory; for --cluster "+clusterSbx+" only")
	townClusterPlanCmd.Flags().StringVar(&clusterPlanKubeconfigs.sbx.values, "sbx-values", "",
		"the chart's values file; for --cluster "+clusterSbx+" only")
	townClusterPlanCmd.Flags().StringVar(&clusterPlanKubeconfigs.sbx.helm, "helm", "",
		"the helm binary, empty for helm on PATH; for --cluster "+clusterSbx+" only")
	townClusterCmd.AddCommand(townClusterPlanCmd)
}

// planRevisionIsNumber reports whether a revision annotation is a positive whole
// number. The controller stamps 1, 2, 3 and so on; zero, a sign, a fraction or any
// other text is not a revision the plan can trust.
func planRevisionIsNumber(revision string) bool {
	n, err := strconv.ParseUint(revision, 10, 64)
	return err == nil && n > 0
}

// planLiveDeployment is one rendered file read against the cluster: its kind and
// name, the revision and resourceVersion a Deployment holds, whether the cluster
// lacks it, the drift compare's lines for the rendered fields that differ, and the
// two objects the compare read. A StatefulSet carries its ControllerRevision's
// revision and no resourceVersion; any other kind carries its kind, name and
// rendered body; Live is set only for a Deployment the cluster holds.
type planLiveDeployment struct {
	Kind            string
	Name            string
	Namespace       string
	Revision        string
	ResourceVersion string
	Absent          bool
	Lines           []string
	Rendered        map[string]any
	Live            map[string]any
}

// planLiveVersions reads the Deployment a rendered file names with one get
// through the drift command's read: the revision and resourceVersion the cluster
// holds for it, as the annotation and the metadata read, beside the drift
// compare's lines (objectDrift) for the rendered fields that differ, each
// prefixed by the resource. A Deployment the cluster does not hold is a normal
// plan: absent, with no revision and no lines. A failed get, a held Deployment
// with no revision annotation, a revision that is not a positive whole number, no
// resourceVersion, or an answer that is no object at all, is an error: an empty
// or unreadable value would let a later apply pass as unchanged. A StatefulSet
// is handed to planLiveStatefulSet, which records the revision its
// ControllerRevision names; a CronJob is read for the live object its images are
// kept from, with no revision or resourceVersion; any other kind reads no further
// than its kind, name and rendered body, so the plan can leave a Secret or a Pod
// out without a cluster read.
func planLiveVersions(ctx context.Context, kube update.RunFunc, body []byte) (planLiveDeployment, error) {
	// The file's own fields are the rendered side of the compare, decoded as the
	// drift compare decodes a rendered object, so the lines name the fields the
	// apply would change.
	var rendered map[string]any
	if err := yaml.Unmarshal(body, &rendered); err != nil {
		return planLiveDeployment{}, fmt.Errorf("gt town cluster plan: cannot read a rendered file's kind, so no plan was written: %w", err)
	}
	kind, ok := rendered["kind"].(string)
	if !ok {
		return planLiveDeployment{}, fmt.Errorf("gt town cluster plan: a rendered file has no kind to read, so no plan was written")
	}
	metadata, _ := rendered["metadata"].(map[string]any)
	name, _ := metadata["name"].(string)
	namespace, _ := metadata["namespace"].(string)
	read := planLiveDeployment{Kind: kind, Name: name, Namespace: namespace}
	switch kind {
	case "Deployment":
		// Compared with the cluster below.
	case "StatefulSet":
		return planLiveStatefulSet(ctx, kube, rendered)
	case "CronJob":
		// The live object keeps the CronJob's images (planKeepLiveImages); no
		// revision or resourceVersion is read, and no field is compared.
		live, absent, err := readLiveObject(ctx, clusterDriftDeps{kubectl: kube}, "cronjob/"+name, namespace, false)
		if err != nil {
			return planLiveDeployment{}, fmt.Errorf("gt town cluster plan: %w, so no plan was written", err)
		}
		read.Absent = absent
		read.Live = live
		read.Rendered = rendered
		return read, nil
	default:
		read.Rendered = rendered
		return read, nil
	}
	resource := "deployment/" + name
	live, absent, err := readLiveObject(ctx, clusterDriftDeps{kubectl: kube}, resource, namespace, false)
	if err != nil {
		return planLiveDeployment{}, fmt.Errorf("gt town cluster plan: %w, so no plan was written", err)
	}
	if absent {
		read.Absent = true
		return read, nil
	}
	diff, err := objectDrift(kind, rendered, live)
	if err != nil {
		return planLiveDeployment{}, fmt.Errorf("gt town cluster plan: cannot compare %s with its live object, so no plan was written: %w", resource, err)
	}
	liveMetadata, _ := live["metadata"].(map[string]any)
	annotations, _ := liveMetadata["annotations"].(map[string]any)
	revision, _ := annotations[planRevisionAnnotation].(string)
	if revision == "" {
		return planLiveDeployment{}, fmt.Errorf("gt town cluster plan: %s in %s has no revision annotation, so no plan was written", resource, namespace)
	}
	if !planRevisionIsNumber(revision) {
		return planLiveDeployment{}, fmt.Errorf("gt town cluster plan: %s in %s has revision %q, which is not a positive whole number, so no plan was written", resource, namespace, revision)
	}
	resourceVersion, _ := liveMetadata["resourceVersion"].(string)
	if resourceVersion == "" {
		return planLiveDeployment{}, fmt.Errorf("gt town cluster plan: %s in %s has no resourceVersion, so no plan was written", resource, namespace)
	}
	read.Revision = revision
	read.ResourceVersion = resourceVersion
	read.Lines = make([]string, len(diff))
	for i, line := range diff {
		read.Lines[i] = planDiffLine(resource, line)
	}
	read.Rendered = rendered
	read.Live = live
	return read, nil
}

// planRunnerRead reads a forgejo runner ConfigMap or claim as the drift compare
// reads it, refusing the plan when the read or compare fails.
func planRunnerRead(ctx context.Context, kube update.RunFunc, read planLiveDeployment) (planLiveDeployment, error) {
	resource := strings.ToLower(read.Kind) + "/" + read.Name
	live, absent, err := readLiveObject(ctx, clusterDriftDeps{kubectl: kube}, resource, read.Namespace, false)
	if err != nil {
		return planLiveDeployment{}, fmt.Errorf("gt town cluster plan: %w, so no plan was written", err)
	}
	read.Absent, read.Live = absent, live
	if absent {
		return read, nil
	}
	diff, err := objectDrift(read.Kind, read.Rendered, live)
	if err != nil {
		return planLiveDeployment{}, fmt.Errorf("gt town cluster plan: cannot compare %s with its live object, so no plan was written: %w", resource, err)
	}
	read.Lines = make([]string, len(diff))
	for i, line := range diff {
		read.Lines[i] = planDiffLine(resource, line)
	}
	return read, nil
}

// planRunnerChanged reports whether a runner object differs from the cluster's:
// absent, a rendered field differs, or a runner Deployment's image differs, which
// the drift compare skips and the plan applies rather than keeping the live one.
func planRunnerChanged(read planLiveDeployment) (bool, error) {
	if read.Absent || len(read.Lines) > 0 {
		return true, nil
	}
	if read.Kind != deploymentKind {
		return false, nil
	}
	return planImageRollDiffers(read.Rendered, read.Live)
}

// planDiffLine is one line the plan prints after the phases: the resource the
// drift compare read, then the compare's line as `gt town cluster drift` prints
// it, value or fingerprint as that command decides.
func planDiffLine(resource, line string) string {
	return resource + ": " + line
}

// planStaticTargets is the drift target of every static object of the render, in
// the render's order, each built by planStaticTarget. A target that cannot be
// built refuses the plan. A resource and namespace the set holds twice also
// refuses it: the plan would read one object twice and compare the second copy
// against nothing that could differ.
func planStaticTargets(objects []k8s.StaticObject) ([]driftTarget, error) {
	targets := make([]driftTarget, 0, len(objects))
	seen := make(map[string]bool, len(objects))
	for _, object := range objects {
		target, err := planStaticTarget(object)
		if err != nil {
			return nil, err
		}
		key := target.resource + " " + target.namespace
		if seen[key] {
			return nil, fmt.Errorf("the static %s is compared twice, so the set holds it twice", staticObjectLabel(object))
		}
		seen[key] = true
		targets = append(targets, target)
	}
	return targets, nil
}

// planStaticTarget is the drift target of one static object: a Secret's declared
// fields, read by planSecretTarget, and any other kind's by the drift walk's own
// builder, so no rule is copied here.
func planStaticTarget(object k8s.StaticObject) (driftTarget, error) {
	if object.Kind == secretKind {
		return planSecretTarget(object)
	}
	return staticObjectTarget(object)
}

// planReadTargets is the static targets the plan compares: every target but a
// Secret or a ServiceAccount outside namespace. The deployer may not read Secrets,
// and a ServiceAccount outside the render's namespace is left to the hand apply, so
// the plan makes no read of either; the render's loop prints each as not planned.
func planReadTargets(targets []driftTarget, namespace string) []driftTarget {
	read := make([]driftTarget, 0, len(targets))
	for _, target := range targets {
		if (target.kind == secretKind || target.kind == serviceAccountKind) && target.namespace != namespace {
			continue
		}
		read = append(read, target)
	}
	return read
}

// planPhasePKind reports whether a kind is phase P's: the admission policies and
// their bindings, the RBAC objects, the priority classes and Namespaces. Apply
// refuses the Role kinds in phase W on the control cluster, and the deployer's
// policy certificate is the one granted them, so every document of these kinds
// goes to P, whether the static set or the render wrote it.
func planPhasePKind(kind string) bool {
	switch kind {
	case namespaceKind, roleKind, roleBindingKind, clusterRoleKind, clusterRoleBindingKind,
		validatingPolicyKind, validatingPolicyBindKind, priorityClassKind:
		return true
	}
	return false
}

// planRenderedReads reads every rendered file as planLiveVersions reads it, so
// each is read once, and builds the drift target of each document of a phase P
// kind the static set does not hold, in the render's order, through the static
// objects' target builder: an absent object is a difference, and a document the
// builder cannot make a target of refuses the plan.
func planRenderedReads(ctx context.Context, kube update.RunFunc, names []string, bodies [][]byte, staticDocs map[string]bool) ([]planLiveDeployment, []driftTarget, error) {
	reads := make([]planLiveDeployment, len(names))
	var targets []driftTarget
	for i := range names {
		read, err := planLiveVersions(ctx, kube, bodies[i])
		if err != nil {
			return nil, nil, err
		}
		reads[i] = read
		if staticDocs[string(bodies[i])] || !planPhasePKind(read.Kind) {
			continue
		}
		object := k8s.StaticObject{
			Kind:      read.Kind,
			Name:      read.Name,
			Namespace: read.Namespace,
			Cluster:   staticTargetKinds[read.Kind],
			Doc:       bodies[i],
		}
		target, err := planStaticTarget(object)
		if err != nil {
			return nil, nil, fmt.Errorf("gt town cluster plan: the rendered %s cannot be made into a target, so no plan was written: %w", staticObjectLabel(object), err)
		}
		targets = append(targets, target)
	}
	return reads, targets, nil
}

// planSecretTarget is the drift target of a static Secret: its document without
// its data and stringData, which the cluster owns and fills, so a Secret is
// compared on the fields its document declares and never on its data. A Secret
// that carries data refuses the plan: the plan compares declared fields only, so
// it would not compare what the cluster fills. The document is validated by
// staticObjectDoc, so one that names another object refuses the plan. A Secret
// the cluster does not hold is drift.
func planSecretTarget(object k8s.StaticObject) (driftTarget, error) {
	if !object.SecretNoData {
		return driftTarget{}, fmt.Errorf("the static %s carries data and was not read, so the plan would not compare what the cluster fills", staticObjectLabel(object))
	}
	doc, err := staticObjectDoc(object)
	if err != nil {
		return driftTarget{}, err
	}
	declared := make(map[string]any, len(doc.body))
	for key, value := range doc.body {
		switch key {
		case "data", "stringData":
			continue
		}
		declared[key] = value
	}
	target := namespacedDriftTarget(secretKind, object.Name, object.Namespace, declared)
	target.absentIsDrift = true
	return target, nil
}

// planStaticDifferences is the drift compare's lines for the static objects, in
// the render's order, each prefixed by the resource as the drift command prints
// it, and two answers: whether a target other than a Secret differs, which the
// image-roll refusal reads, and whether a target other than a Secret or a
// ServiceAccount differs, which decides phase P. Every target is
// read even after one differs, so a failed read refuses the plan. The Secret's
// and the ServiceAccounts' lines are returned, but their differences alone never
// make the plan list phase P: the plan leaves the Secret out, and the
// ServiceAccounts are phase W in the render's namespace or left to the hand
// apply, so phase P holds no document of either kind.
func planStaticDifferences(ctx context.Context, encode func(io.Writer, any) error, kube update.RunFunc, targets []driftTarget) ([]string, bool, bool, error) {
	d := clusterDriftDeps{render: clusterRenderDeps{encode: encode}, kubectl: kube}
	var lines []string
	var differs, phasePDiffers bool
	for _, target := range targets {
		diff, err := target.differences(ctx, d)
		if err != nil {
			return nil, false, false, err
		}
		// The Secret is left out, and a ServiceAccount is phase W or the hand
		// apply's, so neither difference alone lists phase P.
		if len(diff) > 0 && target.kind != secretKind {
			differs = true
			phasePDiffers = phasePDiffers || target.kind != serviceAccountKind
		}
		for _, line := range diff {
			lines = append(lines, planDiffLine(target.resource, line))
		}
	}
	return lines, differs, phasePDiffers, nil
}

// runTownClusterPlan renders the recorded flags' desired set with
// runClusterRender, reads each rendered Deployment, StatefulSet, static object and
// phase P document through kube, writes plan.json into outDir with writeJSON, and
// prints the phases, the drift compare's differences and the short plan id to out.
// The forgejo runner objects and the Forgejo server's Deployment join the plan in
// phase W, after the render's files, only when one differs from the cluster's.
// The plan takes the file set, its apply order and its bytes
// from the render's own writes, so the id names exactly what the render wrote; the
// render's own output is dropped. A file is phase P when its bytes are one of the
// static set's and its kind is not ServiceAccount, or its kind is one phase P
// holds, the admission policies and their bindings, the RBAC objects, the
// priority classes and Namespaces, since apply refuses those kinds in phase W; a
// static ServiceAccount in the render's namespace is phase W. Phase P is listed
// only when a document other than the static Secret or a ServiceAccount differs
// from the cluster's, the render's own documents of those kinds compared the way
// the static set's are: when none does, plan.json and the id name the workloads
// alone, and the phases line names only W. A rendered Secret or Pod is left out
// of plan.json, the id, the counts and the dry runs, and so is a static
// ServiceAccount outside the render's namespace; each is printed as not planned,
// since apply refuses a Secret and the Pods are for by-hand use. A phase with
// files whose
// kubeconfig flag is missing (phaseKubeconfig) is refused. Each file is then sent
// as a server-side dry run under its phase's kubeconfig, its output recorded on
// the file in plan.json; a dry run that fails for any file ends the plan non-zero
// and writes no plan.json. A plan whose rendered static set holds a
// Secret document deploy/k8s does not review is refused before the static objects
// are read, since Secrets stay operator-created. Every Secret the
// Deployments mount is then checked with internal/secretpreflight under the apply
// kubeconfig: a missing one refuses the plan by name, a read it could not judge
// is an error, never a missing Secret, unless only the plan's own
// deployer-secret-names Role grants it, which defers it. A plan whose
// only differences are container images and the polecat-image annotation is refused,
// naming the update Job that rolls an image, since an apply the plan drives would be
// a roll with no wait and no record, unless the dry run reports a listed
// file that is not a Deployment created. Each planned Deployment the cluster
// holds is kept on the live images it runs: the kept bytes are what it lists,
// hashes and dry-runs, and they overwrite its file once the plan is not a roll;
// a failed write refuses, and the kept lines print before the differences.
// The differences
// print after the phases, the static objects' and the render's own phase P
// documents' then each Deployment's in apply order, and the short id is the last
// line. plan.json is written only after every
// read succeeds and every dry run passed, and the output only after it is
// written, so a refusal, a render error, a failed read, a failed dry run or a
// failed write prints nothing.
func runTownClusterPlan(ctx context.Context, d clusterRenderDeps, kube update.RunFunc, out io.Writer, outDir string, kubeconfigs planFlags, writeJSON func(path string, v any) error) error {
	cluster, err := planClusterFor(kubeconfigs)
	if err != nil {
		return err
	}
	if cluster == clusterSbx {
		return runSbxPlan(ctx, d, kube, out, outDir, kubeconfigs, writeJSON)
	}
	// Every live read is made as the deployer's apply identity; an empty flag
	// leaves the reads on kube, and a bad kubeconfig refuses before any call.
	if err := checkClusterKubeconfig(kubeconfigs.applyKubeconfig); err != nil {
		return err
	}
	readKube := kube
	if kubeconfigs.applyKubeconfig != "" {
		readKube = applyKubeconfigRunner(kube, kubeconfigs.applyKubeconfig)
	}
	f, root, err := planRecordedFlags(d.findTown, outDir)
	if err != nil {
		return err
	}
	// The plan renders the image values' polecat reference, as the roll does.
	valuesDir := renderDirUnder(f.dir, root)
	f.polecatImage, _, err = recordedPolecatImage(f.polecatImage, valuesDir)
	if err != nil {
		return fmt.Errorf("gt town cluster plan: %w, so no plan.json was written", err)
	}
	// The render's namespace decides which static ServiceAccounts phase W may
	// write, resolved as the render resolves it.
	renderNamespace := f.namespace
	if renderNamespace == "" {
		renderNamespace = k8sdaemon.DefaultNamespace
	}
	var names []string
	var bodies [][]byte
	write := d.writeFile
	d.writeFile = func(path string, data []byte) error {
		if err := write(path, data); err != nil {
			return err
		}
		names = append(names, filepath.Base(path))
		bodies = append(bodies, data)
		return nil
	}
	// The static documents are the render's static set, which the render writes as
	// their reviewed bytes, so a file is phase P exactly when its bytes are one of them.
	staticDocs := map[string]bool{}
	var staticObjects []k8s.StaticObject
	build := d.build
	d.build = func(v k8sdaemon.Values) (k8sdaemon.Manifests, error) {
		m, err := build(v)
		if err != nil {
			return m, err
		}
		staticObjects = m.Static
		for _, object := range m.Static {
			staticDocs[string(object.Doc)] = true
		}
		return m, nil
	}
	d.findTown = func() (string, error) { return root, nil }
	// The town's running values file is the live render's to settle: a plan is a
	// review, so it leaves the file the pair-ready check reads as it was.
	d.writeTownValues = func(string, imagevalues.Values) error { return nil }
	d.out = io.Discard
	if err := runClusterRender(d, f); err != nil {
		return err
	}
	// The runner objects and the Forgejo server's Deployment follow the render's files in apply order, gate before aux.
	runners := d.runners
	if runners == nil {
		runners = planRunnerAndForgejoFiles
	}
	runnerFiles, err := runners()
	if err != nil {
		return fmt.Errorf("gt town cluster plan: %w, so no plan.json was written", err)
	}
	runnerFrom := len(names)
	for _, runner := range runnerFiles {
		if err := d.writeFile(filepath.Join(outDir, runner.Name), runner.Body); err != nil {
			return fmt.Errorf("gt town cluster plan: cannot write the runner object %s, so no plan.json was written: %w", runner.Name, err)
		}
	}
	// Every static object builds its target through the drift walk's builder, so a
	// static document that names another object refuses the plan here, before
	// plan.json is written. Each target is then read, and a read that fails refuses
	// the plan the same way; a target other than the Secret that returns lines is
	// the difference that decides whether phase P is listed. A Secret or ServiceAccount
	// outside the render's namespace is built but not read (planReadTargets).
	targets, err := planStaticTargets(staticObjects)
	if err != nil {
		return fmt.Errorf("gt town cluster plan: %w, so no plan was written", err)
	}
	// The plan may hold only the static Secret documents deploy/k8s reviews, and
	// it refuses before the static objects are read, so a read's cause cannot
	// stand in for the guard's. Secrets stay operator-created.
	unreviewed, err := planUnreviewedStaticSecret(staticObjects, d.reviewedStatic)
	if err != nil {
		return fmt.Errorf("gt town cluster plan: %w, so no plan.json was written", err)
	}
	if unreviewed != "" {
		return planUnreviewedSecretRefusal(unreviewed)
	}
	differences, differs, phasePDiffers, err := planStaticDifferences(ctx, d.encode, readKube, planReadTargets(targets, renderNamespace))
	if err != nil {
		return fmt.Errorf("gt town cluster plan: %w, so no plan was written", err)
	}
	// A document of a phase P kind the render wrote itself is compared with its
	// live object the way the static set's are, before any file is listed, since
	// its difference decides whether phase P is listed whole. Every rendered file
	// is read once, here, and the listing below uses these reads.
	reads, renderedTargets, err := planRenderedReads(ctx, readKube, names, bodies, staticDocs)
	if err != nil {
		return err
	}
	lines, renderedDiffers, _, err := planStaticDifferences(ctx, d.encode, readKube, renderedTargets)
	if err != nil {
		return fmt.Errorf("gt town cluster plan: %w, so no plan was written", err)
	}
	differences = append(differences, lines...)
	differs = differs || renderedDiffers
	// Every rendered target is a document of a phase P kind, so its difference
	// lists phase P too.
	phasePDiffers = phasePDiffers || renderedDiffers
	files := make([]planFile, 0, len(names))
	record := planRecord{Cluster: cluster, Files: make([]planRecordFile, 0, len(names))}
	counts := map[string]int{}
	// deployments counts the phase W Deployments and comparable the ones the
	// compare found no difference in; rolls counts the comparable ones whose
	// images differ. The plan compares no other workload kind, so the refusal
	// needs every Deployment comparable and every static object untouched.
	var deployments, comparable, rolls int
	var keptImages []string
	var keptFiles []planFile
	var nonDeployments []planRecordFile
	var daemonFile string
	var plannedReads []planLiveDeployment
	// A rendered Secret or Pod is left out of plan.json, the id, the counts and the
	// dry runs. The Secret is still compared above; a Pod is the render's own, for
	// by-hand use. So is a static ServiceAccount outside the render's namespace:
	// phase W's certificate writes none there, so the hand apply does. Each is
	// named in the output so an operator knows it is not planned.
	var omitted []string
	for i, name := range names {
		read := reads[i]
		staticDoc := staticDocs[string(bodies[i])]
		// A runner ConfigMap or claim is read here; a runner Deployment is read by planLiveVersions.
		runner := i >= runnerFrom
		if runner && read.Kind != deploymentKind {
			if read, err = planRunnerRead(ctx, readKube, read); err != nil {
				return err
			}
		}
		if read.Kind == secretKind || read.Kind == "Pod" ||
			(staticDoc && read.Kind == serviceAccountKind && read.Namespace != renderNamespace) {
			label := read.Kind + " " + read.Name
			if read.Namespace != "" {
				label = read.Kind + " " + read.Namespace + "/" + read.Name
			}
			omitted = append(omitted, label+" is not planned and is applied by hand")
			continue
		}
		// A static ServiceAccount in the render's namespace is phase W, which
		// writes ServiceAccounts there; every other static document is phase P.
		phase := planPhaseWorkloads
		if (staticDoc && read.Kind != serviceAccountKind) || planPhasePKind(read.Kind) {
			phase = planPhaseStatic
		}
		// With no phase P document differing, they change nothing, so phase P is
		// dropped from plan.json and from the id together.
		if phase == planPhaseStatic && !phasePDiffers {
			continue
		}
		// A runner object the cluster holds as rendered is left out, as an unchanged phase P document is.
		if runner {
			changed, err := planRunnerChanged(read)
			if err != nil {
				return fmt.Errorf("gt town cluster plan: cannot compare the runner object %s with the cluster's, so no plan.json was written: %w", name, err)
			}
			if !changed {
				continue
			}
		}
		data := bodies[i]
		// A runner object and the two people-eater objects keep no live image: their rendered image is what the plan applies.
		if planKeepsLiveImages(read, runner) {
			kept, keptLines, err := planKeepLiveImages(data, read.Live, read.Absent)
			if err != nil {
				return fmt.Errorf("gt town cluster plan: cannot compare the images %s names with the cluster's, so no plan.json was written: %w", name, err)
			}
			if len(keptLines) > 0 {
				data, bodies[i] = kept, kept
				keptImages = append(keptImages, keptLines...)
				keptFiles = append(keptFiles, planFile{Name: name, Data: kept})
			}
		}
		// A Role or ClusterRole the cluster lacks is dry-run server-side.
		// control cluster only: gt-sbx returned above.
		var serverSide bool
		if phase == planPhaseStatic {
			serverSide, err = planServerSideCreate(ctx, readKube, read)
			if err != nil {
				return err
			}
		}
		files = append(files, planFile{Name: name, Data: data})
		plannedReads = append(plannedReads, read)
		sum := sha256.Sum256(data)
		differences = append(differences, read.Lines...)
		counts[phase]++
		record.Files = append(record.Files, planRecordFile{Name: name, Phase: phase, SHA256: hex.EncodeToString(sum[:]), Revision: read.Revision, ResourceVersion: read.ResourceVersion, Absent: read.Absent, ServerSide: serverSide})
		if read.Kind != "Deployment" {
			nonDeployments = append(nonDeployments, record.Files[len(record.Files)-1])
		}
		if read.Kind == "Deployment" && read.Name == k8sdaemon.Name {
			daemonFile = name
		}
		// A runner or the people-eater Deployment's image is the plan's to apply, not the update Job's, so it is not counted.
		if !planCountsAsRoll(read, phase, runner) {
			continue
		}
		deployments++
		if read.Absent || len(read.Lines) > 0 {
			continue
		}
		comparable++
		roll, err := planImageRollDiffers(read.Rendered, read.Live)
		if err != nil {
			return fmt.Errorf("gt town cluster plan: cannot compare the images %s names with the cluster's, so no plan.json was written: %w", name, err)
		}
		if roll {
			rolls++
		}
	}
	// The update Job owns an image roll, with the waits and the record an apply
	// does not reach, so a plan holding nothing but a roll refuses
	// unless a listed file that is not a Deployment is one the dry run reports
	// created, since applying that plan creates an object; a failed dry run ends
	// the plan.
	if !differs && rolls > 0 && comparable == deployments {
		results, err := planDryRuns(ctx, kube, outDir, nonDeployments, kubeconfigs)
		if err != nil {
			return err
		}
		created := false
		for _, r := range results {
			if r.Err != nil {
				return fmt.Errorf("%w, so no plan.json was written", r.Err)
			}
			created = created || r.Created
		}
		if !created {
			return planImageRollRefusal()
		}
	}
	// A widening of deployer-policy holds only that ClusterRole when a planned object
	// waits for a name it adds; plannedReads is index-aligned with files.
	var waiting []string
	policyAt, heldAt, err := planHoldForPolicy(ctx, readKube, plannedReads)
	if err != nil {
		return err
	}
	if policyAt >= 0 {
		for _, i := range heldAt {
			read := plannedReads[i]
			waiting = append(waiting, read.Kind+" "+path.Join(read.Namespace, read.Name)+" waits for the next plan")
		}
		waiting = append(waiting, "apply this plan, then plan again")
		counts = map[string]int{record.Files[policyAt].Phase: 1}
		files = []planFile{files[policyAt]}
		record.Files = []planRecordFile{record.Files[policyAt]}
		keptImages, keptFiles = nil, nil
	}
	// The kept bytes replace the rendered files only once the plan is not a roll.
	for _, kept := range keptFiles {
		if err := write(filepath.Join(outDir, kept.Name), kept.Data); err != nil {
			return fmt.Errorf("gt town cluster plan: cannot write the kept images over %s, so no plan.json was written: %w", kept.Name, err)
		}
	}
	// The change class is not part of the id: each dry run derives it after the id is
	// fixed, and planID hashes only each file's name and bytes.
	full, short := planIDFor(cluster, files)
	// A phase with files but no kubeconfig flag is refused: no identity is left to fall back on.
	for _, phase := range []string{planPhaseStatic, planPhaseWorkloads} {
		if counts[phase] == 0 {
			continue
		}
		if _, err := phaseKubeconfig(phase, kubeconfigs); err != nil {
			return err
		}
	}
	record.ID = full
	// Every Secret the Deployments mount must exist before the apply, or the pod
	// waits for it; the phase-kubeconfig loop above refused a missing flag.
	mounted, err := planMountedSecrets(bodies)
	if err != nil {
		return fmt.Errorf("gt town cluster plan: %w, so no plan was written", err)
	}
	deferred, err := planSecretPreflight(ctx, kube, kubeconfigs.applyKubeconfig, mounted, bodies)
	if err != nil {
		return fmt.Errorf("gt town cluster plan: %w", err)
	}
	record.DeferredSecrets = deferred
	// Each file's server-side dry run runs before plan.json is written, and a run
	// that fails for any file ends the plan here: plan.json is written last, so its
	// presence means every file it names passed its dry run. A phase W
	// file whose dry run fails may wait for phase P when the plan's own deployer-apply
	// Role grants its kind.
	kubeconfigs.applyGrants = &planGrantSet{bodies: bodies, namespace: renderNamespace}
	results, err := planDryRuns(ctx, kube, outDir, record.Files, kubeconfigs)
	if err != nil {
		return err
	}
	for i := range results {
		if results[i].Err != nil {
			return fmt.Errorf("%w, so no plan.json was written", results[i].Err)
		}
		// planDryRuns returns one result per file in files order, so result i is the
		// dry run of record.Files[i].
		record.Files[i].DryRun = results[i].Output
		record.Files[i].Change = string(results[i].Change)
		record.Files[i].ImageChanges = results[i].Images
		record.Files[i].ResourceChanges = results[i].Resources
		record.Files[i].DryRunDeferred = results[i].Deferred
	}
	// A changed daemon pod template restarts the daemon with no landing hold.
	// Only a spec-class file can change its template, so an unchanged or annotation-only one makes no read.
	// The operator's --daemon-landing-hold statement admits the change and is recorded.
	var daemonHoldLine string
	for i, rf := range record.Files {
		if rf.Name != daemonFile || rf.Change != string(planChangeSpec) {
			continue
		}
		changed, err := planDaemonTemplateChanges(ctx, kube, results[i].Kubeconfig, outDir, rf)
		if err != nil {
			return fmt.Errorf("%w, so no plan.json was written", err)
		}
		if changed {
			hold := strings.TrimSpace(kubeconfigs.daemonHold)
			if hold == "" {
				return fmt.Errorf("gt town cluster plan: the daemon Deployment's pod template changes, which restarts the daemon with no landing hold; roll it with the update Job (gt-update-<sha12>), which takes the hold, or state the hold with --daemon-landing-hold")
			}
			record.DaemonHold = hold
			daemonHoldLine = "the daemon pod template changes, so the daemon restarts at apply; landing hold stated by the operator: " + hold
		}
	}
	if err := writeJSON(filepath.Join(outDir, planFileName), record); err != nil {
		return fmt.Errorf("gt town cluster plan: cannot write %s, so the plan is not whole and no id was printed: %w", filepath.Join(outDir, planFileName), err)
	}
	// The phases line names only the phases the plan holds, each with its file count.
	var held []string
	if counts[planPhaseStatic] > 0 {
		held = append(held, fmt.Sprintf("%s (static, %d files)", planPhaseStatic, counts[planPhaseStatic]))
	}
	if counts[planPhaseWorkloads] > 0 {
		held = append(held, fmt.Sprintf("%s (workloads, %d files)", planPhaseWorkloads, counts[planPhaseWorkloads]))
	}
	fmt.Fprintf(out, "Phases in apply order: %s\n", strings.Join(held, ", then "))
	// A deferred file's dry run waits for phase P, which the plan's own Role grants.
	for _, rf := range record.Files {
		if rf.DryRunDeferred {
			fmt.Fprintf(out, "File %s: server-side dry run deferred until phase %s is applied (this plan's %s Role grants its kind)\n", rf.Name, planPhaseStatic, planApplyRole)
		}
	}
	for _, secret := range record.DeferredSecrets {
		fmt.Fprintf(out, "Secret %s in namespace %s: not verified until phase %s is applied (this plan's %s Role grants its read)\n", secret.Name, secret.Namespace, planPhaseStatic, k8sdaemon.SecretNamesRole)
	}
	// One line per omitted object, after the phases and before the differences.
	for _, line := range omitted {
		fmt.Fprintln(out, line)
	}
	// One line per StaticExcluded row, in the list's order: the file, its owner and its reason.
	for _, row := range k8s.StaticExcluded {
		fmt.Fprintf(out, "not planned: %s (%s): %s\n", row.File, row.Owner, row.Reason)
	}
	// The kept images, so a preview never keeps one silently, then the daemon
	// hold statement when a pod-template change was planned, then the differences.
	for _, line := range keptImages {
		fmt.Fprintln(out, line)
	}
	if daemonHoldLine != "" {
		fmt.Fprintln(out, daemonHoldLine)
	}
	// The differences follow the phases, then each file whose change is not none, and
	// the short id stays the last line.
	for _, line := range differences {
		fmt.Fprintln(out, line)
	}
	for _, rf := range record.Files {
		if rf.Change != string(planChangeNone) {
			fmt.Fprintf(out, "%s: %s\n", rf.Name, rf.Change)
		}
	}
	for _, line := range waiting {
		fmt.Fprintln(out, line)
	}
	fmt.Fprintln(out, short)
	return nil
}
