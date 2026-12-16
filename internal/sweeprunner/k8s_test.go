package sweeprunner

import (
	"encoding/json"
	"errors"
	"github.com/steveyegge/gastown/internal/buildstamp"
	"github.com/steveyegge/gastown/internal/templates"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// k8sNamePattern is the label rule the Kubernetes API applies to an object's
// name, spelled out in the test rather than taken from the code it checks.
var k8sNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// TestRenderJobGoldenMatches renders one fixed Spec and compares it to the
// checked-in Job, so any change to the document is a change the reviewer sees.
func TestRenderJobGoldenMatches(t *testing.T) {
	t.Parallel()
	plan, err := Kubernetes{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if plan.Job == nil {
		t.Fatal("the Kubernetes plan renders no Job")
	}
	got := string(plan.Job.JSON())
	golden, err := os.ReadFile(filepath.Join("testdata", "k8s-render.golden.json"))
	if err != nil {
		t.Fatalf("reading the golden file: %v\nrendered:\n%s", err, got)
	}
	if got != string(golden) {
		t.Errorf("rendered Job differs from testdata/k8s-render.golden.json\ngot:\n%s\nwant:\n%s", got, golden)
	}
}

// TestRenderJobDindIsANativeSidecar holds the engine to a native sidecar: an
// init container with restartPolicy Always and an exec startup probe on the
// loopback port it binds, so the kubelet starts it before the runner and stops
// it when the runner exits. As a regular container it outlived the runner, the
// Job stayed Running and the run held its share until the deadline (gt-etbor).
func TestRenderJobDindIsANativeSidecar(t *testing.T) {
	t.Parallel()
	plan, err := Kubernetes{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	pod := plan.Job.Spec.Template.Spec
	var dind *Container
	for i := range pod.InitContainers {
		if pod.InitContainers[i].Name == dindContainerName {
			dind = &pod.InitContainers[i]
		}
	}
	if dind == nil {
		t.Fatalf("the Job's initContainers %+v do not hold the %q sidecar", pod.InitContainers, dindContainerName)
	}
	if dind.RestartPolicy != "Always" {
		t.Errorf("dind restartPolicy = %q, want Always: only a native sidecar starts before the runner and ends with the pod", dind.RestartPolicy)
	}
	if dind.StartupProbe == nil || dind.StartupProbe.Exec == nil {
		t.Fatalf("dind renders no exec startupProbe, so the runner races the engine's start")
	}
	wantCommand := []string{"docker", "-H", "tcp://" + dindAddress + ":" + dindPort, "info"}
	if got := dind.StartupProbe.Exec.Command; !slices.Equal(got, wantCommand) {
		t.Errorf("dind startupProbe runs %v, want %v: it must ask the engine on the sidecar's loopback", got, wantCommand)
	}
	if len(pod.Containers) != 1 || pod.Containers[0].Name != runnerContainerName {
		t.Errorf("the Job's containers are %+v, want only %q", pod.Containers, runnerContainerName)
	}
}

// TestSweepDNSOnlyOnTheJobPod holds the Forgejo search domain to the Job's pod,
// which fetches a rig's private module by the bare name, and to no other pod.
func TestSweepDNSOnlyOnTheJobPod(t *testing.T) {
	t.Parallel()
	plan, err := Kubernetes{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if got := plan.Job.Spec.Template.Spec.DNSConfig; got == nil || !slices.Equal(got.Searches, []string{forgejoSearchDomain}) {
		t.Fatalf("the Job pod's dnsConfig = %+v, want the search domain %q", got, forgejoSearchDomain)
	}
	pods := 0
	for _, step := range planSteps(plan) {
		if len(step.Stdin) == 0 {
			continue
		}
		var doc struct {
			Kind string         `json:"kind"`
			Spec map[string]any `json:"spec"`
		}
		if err := json.Unmarshal(step.Stdin, &doc); err != nil {
			t.Fatalf("a document the plan applies does not parse: %v", err)
		}
		if doc.Kind != "Pod" {
			continue
		}
		pods++
		if _, ok := doc.Spec["dnsConfig"]; ok {
			t.Errorf("the %q pod document carries a dnsConfig, want none", doc.Kind)
		}
	}
	if pods != 2 {
		t.Errorf("the plan applies %d Pod documents, want the sync and the reader", pods)
	}
}

// TestDindCPUsShareRendersTheSidecarAndTheRunner holds the sidecar's CPU share
// to the Spec's DindCPUs and the runner to the pod total less it: a Spec that
// names none keeps the default 2, and one whose share leaves the runner nothing
// is refused before a Job is rendered (gt-h7497c).
func TestDindCPUsShareRendersTheSidecarAndTheRunner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		dindCPUs    int
		wantSidecar string
		wantRunner  string
	}{
		{name: "the default share", wantSidecar: "2", wantRunner: "4"},
		{name: "a larger share", dindCPUs: 3, wantSidecar: "3", wantRunner: "3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := goldenSpec()
			spec.CPUs, spec.MemoryGB, spec.Dind, spec.DindCPUs = 6, 24, true, tc.dindCPUs
			plan, err := Kubernetes{}.Render(spec)
			if err != nil {
				t.Fatalf("rendering a 6-CPU pod with dind_cpus %d: %v", tc.dindCPUs, err)
			}
			dind, ok := containerNamed(plan.Job, dindContainerName)
			if !ok {
				t.Fatalf("the Job renders no %q sidecar", dindContainerName)
			}
			if got := dind.Resources.Requests.CPU; got != tc.wantSidecar {
				t.Errorf("the sidecar asks for %s CPUs, want %s", got, tc.wantSidecar)
			}
			runner, ok := containerNamed(plan.Job, runnerContainerName)
			if !ok {
				t.Fatalf("the Job renders no %q container", runnerContainerName)
			}
			if got := runner.Resources.Requests.CPU; got != tc.wantRunner {
				t.Errorf("the runner asks for %s CPUs, want %s: the pod total less the sidecar's share", got, tc.wantRunner)
			}
		})
	}

	for _, tc := range []struct {
		name     string
		dindCPUs int
		dind     bool
	}{
		{name: "a share equal to the pod's CPUs", dindCPUs: 6, dind: true},
		{name: "a share above the pod's CPUs", dindCPUs: 7, dind: true},
		{name: "a share with no sidecar", dindCPUs: 3, dind: false},
		{name: "a negative share", dindCPUs: -1, dind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := goldenSpec()
			spec.CPUs, spec.MemoryGB, spec.Dind, spec.DindCPUs = 6, 24, tc.dind, tc.dindCPUs
			if _, err := (Kubernetes{}).Render(spec); err == nil {
				t.Fatalf("rendered dind_cpus %d with dind %v, want the Spec refused", tc.dindCPUs, tc.dind)
			} else if !strings.Contains(err.Error(), "dindCPUs") {
				t.Errorf("error = %v, want it to name dindCPUs", err)
			}
		})
	}
}

// TestRenderJobStartupProbeRunsInsideThePod holds the engine's startup probe to
// an exec action, which the kubelet runs inside the dind container beside
// dockerd. A tcpSocket or httpGet probe is dialed by the kubelet from the node's
// network namespace, where the engine's loopback is not listening, so it would
// never succeed and the runner would never start (gt-etbor).
func TestRenderJobStartupProbeRunsInsideThePod(t *testing.T) {
	t.Parallel()
	plan, err := Kubernetes{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	dind, ok := containerNamed(plan.Job, dindContainerName)
	if !ok {
		t.Fatalf("the Job renders no %q container", dindContainerName)
	}
	if dind.StartupProbe == nil || dind.StartupProbe.Exec == nil {
		t.Fatalf("the dind startupProbe is %+v, want an exec action run inside the container", dind.StartupProbe)
	}
	if len(dind.StartupProbe.Exec.Command) == 0 {
		t.Errorf("the dind startupProbe exec action runs no command")
	}
	document := string(plan.Job.JSON())
	for _, probe := range []string{`"tcpSocket"`, `"httpGet"`} {
		if strings.Contains(document, probe) {
			t.Errorf("the Job renders %s, which the kubelet dials from the node and never reaches the engine:\n%s", probe, document)
		}
	}
}

// TestRenderJobRunnerDoesNotWaitForSidecarExit holds Job completion to the
// runner: the pod's regular containers are the runner alone, so the Job reports
// Complete when the runner exits rather than waiting for an engine that never
// exits (gt-etbor).
func TestRenderJobRunnerDoesNotWaitForSidecarExit(t *testing.T) {
	t.Parallel()
	plan, err := Kubernetes{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	containers := plan.Job.Spec.Template.Spec.Containers
	if len(containers) != 1 || containers[0].Name != runnerContainerName {
		t.Fatalf("the pod's regular containers are %+v, want only %q: a regular %q container keeps the Job Running after the runner exits", containers, runnerContainerName, dindContainerName)
	}
}

// TestK8sRenderPriorityAndSafety holds the Job to the cluster's rules: it runs at
// the CI priority, one attempt with no restart, off a read-only repo claim into
// its own output claim, with no host path and no privileged container but the
// dind sidecar, which is bounded and bound to the pod's loopback.
func TestK8sRenderPriorityAndSafety(t *testing.T) {
	t.Parallel()
	plan, err := Kubernetes{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if plan.Job == nil {
		t.Fatal("the Kubernetes plan renders no Job")
	}
	pod := plan.Job.Spec.Template.Spec
	if got, want := pod.PriorityClassName, "gt-ci"; got != want {
		t.Errorf("priorityClassName = %q, want the class %q deploy/k8s/priority-classes.yaml defines for CI", got, want)
	}
	if got := pod.RestartPolicy; got != "Never" {
		t.Errorf("restartPolicy = %q, want Never: a run reports its own failure once", got)
	}
	if backoff := plan.Job.Spec.BackoffLimit; backoff == nil || *backoff != 0 {
		t.Errorf("backoffLimit = %v, want 0: a failed run is not retried", backoff)
	}
	runner, ok := containerNamed(plan.Job, runnerContainerName)
	if !ok {
		t.Fatalf("the Job renders no %q container", runnerContainerName)
	}
	if runner.Resources == nil {
		t.Fatalf("the %q container renders no resources, so the run has no share", runnerContainerName)
	}
	if requests, limits := runner.Resources.Requests, runner.Resources.Limits; requests != limits {
		t.Errorf("the runner's requests %+v differ from its limits %+v: the share must be promised, not burst", requests, limits)
	}
	// The Spec's cpus and memory are the pod's total; the dind sidecar's fixed
	// share comes out of it, and the runner gets the rest.
	spec := goldenSpec()
	total, err := PodRequestTotal(pod)
	if err != nil {
		t.Fatalf("the Job's pod request: %v", err)
	}
	if want := (Amount{CPU: int64(spec.CPUs) * 1000, Memory: int64(spec.MemoryGB) << 30}); total != want {
		t.Errorf("the pod asks for %s, want the Spec's pod total %s", total, want)
	}
	if document := string(plan.Job.JSON()); strings.Contains(document, "hostPath") {
		t.Errorf("the Job mounts a host path, which ties the run to one node:\n%s", document)
	}
	for _, volume := range pod.Volumes {
		if volume.PersistentVolumeClaim == nil && volume.EmptyDir == nil {
			t.Errorf("volume %q names no source", volume.Name)
		}
	}
	if got, want := privilegedContainers(plan.Job), []string{dindContainerName}; !slices.Equal(got, want) {
		t.Errorf("privileged containers = %v, want only the dind sidecar %v", got, want)
	}
	dind, ok := containerNamed(plan.Job, dindContainerName)
	if !ok {
		t.Fatalf("the Job renders no %q container", dindContainerName)
	}
	if dind.Image != templates.SweepDindImage {
		t.Errorf("dind image = %q, want templates.SweepDindImage %q", dind.Image, templates.SweepDindImage)
	}
	if got, want := dind.Args, []string{"dockerd", "--host=tcp://127.0.0.1:" + dindPort, "--tls=false"}; !slices.Equal(got, want) {
		t.Errorf("dind args = %v, want %v: an engine bound to any other address answers at the pod IP, where every pod on the cluster can drive it", got, want)
	}
	if dind.Resources == nil {
		t.Fatalf("the %q container renders no resources, so the sidecar competes for the node's CPU and memory without a bound", dindContainerName)
	}
	if requests, limits := dind.Resources.Requests, dind.Resources.Limits; requests != limits {
		t.Errorf("dind requests %+v differ from its limits %+v: the sidecar's share is bounded like the runner's", requests, limits)
	}
	repo, ok := volumeMountNamed(plan.Job, repoVolume)
	if !ok {
		t.Fatalf("the Job mounts no %q volume", repoVolume)
	}
	if !repo.ReadOnly {
		t.Errorf("the repo mount is writable; a run reads the repository and never writes it")
	}
	out, ok := volumeMountNamed(plan.Job, outVolume)
	if !ok {
		t.Fatalf("the Job mounts no %q volume", outVolume)
	}
	if out.ReadOnly {
		t.Errorf("the output mount is read-only; the run writes result.json there")
	}

	t.Run("without dind", func(t *testing.T) {
		t.Parallel()
		spec := goldenSpec()
		spec.Dind = false
		plain, err := Kubernetes{}.Render(spec)
		if err != nil {
			t.Fatalf("rendering a spec without dind: %v", err)
		}
		if got := privilegedContainers(plain.Job); len(got) != 0 {
			t.Errorf("a run without dind renders privileged containers %v", got)
		}
		document := string(plain.Job.JSON())
		if strings.Contains(document, "privileged") {
			t.Errorf("a run without dind renders privileged:\n%s", document)
		}
		if _, ok := containerNamed(plain.Job, dindContainerName); ok {
			t.Errorf("a run without dind renders the %q sidecar", dindContainerName)
		}
		runner, ok := containerNamed(plain.Job, runnerContainerName)
		if !ok {
			t.Fatalf("the Job renders no %q container", runnerContainerName)
		}
		for _, env := range runner.Env {
			if env.Name == "DOCKER_HOST" {
				t.Errorf("a run without dind points the runner at an engine it did not start: %s=%s", env.Name, env.Value)
			}
		}
		for _, volume := range plain.Job.Spec.Template.Spec.Volumes {
			if volume.Name == dindVolume {
				t.Errorf("a run without dind renders the %q volume", dindVolume)
			}
		}
		if got := plain.Job.Spec.Template.Spec.PriorityClassName; got != "gt-ci" {
			t.Errorf("a run without dind has priorityClassName %q, want the CI class", got)
		}
	})
}

// TestK8sJobLifeIsBounded holds the Job to a deadline and a TTL, so a run that
// hangs gives its share back and a Job nobody tore down does not outlive its
// run.
func TestK8sJobLifeIsBounded(t *testing.T) {
	t.Parallel()
	plan, err := Kubernetes{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if plan.Job == nil {
		t.Fatal("the Kubernetes plan renders no Job")
	}
	deadline := plan.Job.Spec.ActiveDeadlineSeconds
	if deadline == nil || *deadline <= 0 {
		t.Errorf("activeDeadlineSeconds = %v, want a positive ceiling: a pod hung on one package holds its share forever", deadline)
	}
	ttl := plan.Job.Spec.TTLSecondsAfterFinished
	if ttl == nil || *ttl <= 0 {
		t.Errorf("ttlSecondsAfterFinished = %v, want the finished Job removed by the cluster", ttl)
	}
}

// TestK8sPriorityClassIsDeclared holds the class the Job runs at to the class
// the cluster's manifest declares, so a rename there fails here rather than at
// apply time (deploy/k8s/priority-classes.yaml).
func TestK8sPriorityClassIsDeclared(t *testing.T) {
	t.Parallel()
	manifest, err := os.ReadFile(filepath.Join("..", "..", "deploy", "k8s", "priority-classes.yaml"))
	if err != nil {
		t.Fatalf("reading the cluster's priority classes: %v", err)
	}
	classes := declaredPriorityClasses(string(manifest))
	if !slices.Contains(classes, PriorityClass) {
		t.Errorf("the Job runs at %q, which deploy/k8s/priority-classes.yaml does not declare; it declares %v", PriorityClass, classes)
	}
}

// priorityClassDecl is the manifest's `metadata: {name: <class>}` in the flow
// style the file writes it in.
var priorityClassDecl = regexp.MustCompile(`(?m)^metadata:\s*\{\s*name:\s*([a-z0-9-]+)`)

// declaredPriorityClasses returns the names the manifest declares, in file
// order.
func declaredPriorityClasses(manifest string) []string {
	var names []string
	for _, match := range priorityClassDecl.FindAllStringSubmatch(manifest, -1) {
		names = append(names, match[1])
	}
	return names
}

// TestBackendsShareValidation holds both backends to one table: every Spec the
// Docker backend refuses the Kubernetes one refuses with the same error text, so
// the engine cannot change which inputs a run accepts.
func TestBackendsShareValidation(t *testing.T) {
	t.Parallel()
	for _, row := range invalidSpecRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			spec := goldenSpec()
			row.set(&spec)
			_, dockerErr := Docker{}.Render(spec)
			_, k8sErr := Kubernetes{}.Render(spec)
			if dockerErr == nil || k8sErr == nil {
				t.Fatalf("docker error = %v, kubernetes error = %v; want both to refuse the Spec", dockerErr, k8sErr)
			}
			if dockerErr.Error() != k8sErr.Error() {
				t.Errorf("the backends refuse the Spec differently:\ndocker:     %v\nkubernetes: %v", dockerErr, k8sErr)
			}
			if !strings.Contains(k8sErr.Error(), "spec."+row.field) {
				t.Errorf("kubernetes error %q does not name spec.%s", k8sErr, row.field)
			}
		})
	}
}

// TestK8sNamesFitTheObjectRules holds every name the Job makes to the rule the
// API enforces, including for a rig and run id long enough to need cutting, and
// keeps two runs' names apart after the cut.
func TestK8sNamesFitTheObjectRules(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	spec.Rig = strings.Repeat("Rig_", 20)
	spec.RunID = strings.Repeat("run.", 15)
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering a spec with long names: %v", err)
	}
	names := map[string]string{
		"Job":        plan.Job.Metadata.Name,
		"repo claim": RepoClaimName(spec.Rig),
		"out claim":  OutClaimName(spec),
		"sync pod":   syncPodName(spec),
		"reader pod": readerName(spec),
	}
	for _, volume := range plan.Job.Spec.Template.Spec.Volumes {
		if volume.PersistentVolumeClaim != nil {
			names[volume.Name+" volume"] = volume.PersistentVolumeClaim.ClaimName
		}
	}
	for what, name := range names {
		if len(name) > 63 || !k8sNamePattern.MatchString(name) {
			t.Errorf("the %s name %q is not a DNS-1123 label of at most 63 characters", what, name)
		}
	}
	for key, value := range plan.Job.Metadata.Labels {
		if len(value) > 63 || !k8sNamePattern.MatchString(value) {
			t.Errorf("the Job's %s label value %q is not a DNS-1123 label of at most 63 characters", key, value)
		}
	}

	other := spec
	other.RunID += "x"
	if JobName(other) == JobName(spec) {
		t.Errorf("two runs with different ids share the Job name %q", JobName(spec))
	}
	if OutClaimName(other) == OutClaimName(spec) {
		t.Errorf("two runs with different ids share the output claim %q", OutClaimName(spec))
	}

	// Ids a label cannot hold as written must not read the same once sanitised:
	// two runs that did would share a Job and an output claim, and one run's
	// teardown would remove the other's.
	for _, pair := range [][2]string{
		{"run.1", "run-1"},
		{"run_1", "run-1"},
		{"Run-1", "run-1"},
		{"-run-1", "run-1"},
		{"..", "-"},
	} {
		left, right := goldenSpec(), goldenSpec()
		left.RunID, right.RunID = pair[0], pair[1]
		if got := JobName(left); got == JobName(right) {
			t.Errorf("run ids %q and %q share the Job name %q", pair[0], pair[1], got)
		}
		if got := OutClaimName(left); got == OutClaimName(right) {
			t.Errorf("run ids %q and %q share the output claim %q", pair[0], pair[1], got)
		}
	}
}

// TestTeardownRemovesTheSyncPodButNotTheRepoClaim holds the teardown to every
// object the run made and to the claim it must leave: the sync pod, the Job, the
// reader pod and the output claim are removed, and the repo claim is not,
// because every run of the rig reuses it.
func TestTeardownRemovesTheSyncPodButNotTheRepoClaim(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if got := len(plan.Steps) - len(plan.Teardown()); got != 0 {
		t.Errorf("the plan renders %d steps beside the teardown; the Job is the run's whole start", got)
	}
	teardown := plan.Teardown()
	want := []struct {
		resource string
		selects  string
		suffix   string
	}{
		// The sync pod is selected by the run label, so a launch that lost the
		// create race removes no other run's pod.
		{"pod", runLabelSelector(spec), ""},
		{"job", JobName(spec), ""},
		{"pod", readerName(spec), ""},
		{"persistentvolumeclaim", OutClaimName(spec), "--ignore-not-found --wait=false"},
	}
	if len(teardown) != len(want) {
		t.Fatalf("the plan renders %d teardown steps, want %d: %v", len(teardown), len(want), teardown)
	}
	for i, w := range want {
		argv := teardown[i].Argv
		if !slices.Contains(argv, "delete") || !slices.Contains(argv, w.resource) || !slices.Contains(argv, w.selects) {
			t.Errorf("teardown %d runs %v, want the %s selected by %q removed", i, argv, w.resource, w.selects)
		}
		if w.suffix != "" && !strings.HasSuffix(strings.Join(argv, " "), "delete "+w.resource+" "+w.selects+" "+w.suffix) {
			t.Errorf("teardown %d runs %v, want it to end %q", i, argv, "delete "+w.resource+" "+w.selects+" "+w.suffix)
		}
		if slices.Contains(argv, RepoClaimName(spec.Rig)) {
			t.Errorf("teardown %d runs %v, which removes the repo claim %q every run reuses", i, argv, RepoClaimName(spec.Rig))
		}
	}
}

// TestRenderPlanSyncsTheRepoClaimFirst holds the launch to the sync stage's
// order: the repo claim is applied, a sync pod is applied and waited for, the
// host bare repository's contents are copied in, the copy is chowned to the
// runner, the sync pod is removed, and only then are the output claim and the
// Job applied.
func TestRenderPlanSyncsTheRepoClaimFirst(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if len(plan.Apply) != 15 {
		t.Fatalf("the plan applies %d steps, want the mirror's clone, its HEAD check and fetch, the repo claim, the wait out of a terminating sync pod, the sync pod, its Ready wait, the copy, the chown, its removal, the stale output claims' removal, the run's own claim's removal, the output claim, the cache claim and the Job: %v", len(plan.Apply), plan.Apply)
	}

	var repoClaim Claim
	if err := json.Unmarshal(plan.Apply[3].Stdin, &repoClaim); err != nil {
		t.Fatalf("the first apply is not a document: %v", err)
	}
	if repoClaim.Kind != "PersistentVolumeClaim" || repoClaim.Metadata.Name != RepoClaimName(spec.Rig) {
		t.Errorf("the first apply is a %s %q, want the repo claim %q", repoClaim.Kind, repoClaim.Metadata.Name, RepoClaimName(spec.Rig))
	}
	if !slices.Equal(repoClaim.Spec.AccessModes, []string{"ReadWriteOnce"}) {
		t.Errorf("the repo claim's access modes are %v, want one read-write mount", repoClaim.Spec.AccessModes)
	}
	if got := repoClaim.Spec.Resources.Requests["storage"]; got != repoClaimStorage {
		t.Errorf("the repo claim requests storage %q, want %q", got, repoClaimStorage)
	}

	var syncPod Pod
	if err := json.Unmarshal(plan.Apply[5].Stdin, &syncPod); err != nil {
		t.Fatalf("the second apply is not a document: %v", err)
	}
	if syncPod.Kind != "Pod" || syncPod.Metadata.Name != syncPodName(spec) {
		t.Errorf("the second apply is a %s %q, want the sync pod %q", syncPod.Kind, syncPod.Metadata.Name, syncPodName(spec))
	}
	// Created, not applied: a second sync pod for the rig must fail
	// AlreadyExists rather than take the claim from a sync already using it.
	if argv := plan.Apply[5].Argv; !slices.Contains(argv, "create") || slices.Contains(argv, "apply") {
		t.Errorf("the second apply runs %v, want a kubectl create of the sync pod", argv)
	}
	if len(syncPod.Spec.Containers) != 1 || syncPod.Spec.Containers[0].Image != spec.Image {
		t.Errorf("the sync pod's containers are %+v, want one running the Spec's image %q", syncPod.Spec.Containers, spec.Image)
	}

	if argv := plan.Apply[6].Argv; !slices.Contains(argv, "wait") || !slices.Contains(argv, "pod/"+syncPodName(spec)) {
		t.Errorf("the third apply runs %v, want a wait for the sync pod %q", argv, syncPodName(spec))
	}
	cp := plan.Apply[7].Argv
	if !slices.Contains(cp, "cp") || !slices.Contains(cp, spec.Snapshot+"/.") || !slices.Contains(cp, syncPodName(spec)+":"+RepoMount) {
		t.Errorf("the fourth apply runs %v, want the mirror %q copied into the sync pod at %s", cp, spec.Snapshot+"/.", RepoMount)
	}
	exec := strings.Join(plan.Apply[8].Argv, " ")
	if !strings.Contains(exec, "exec "+syncPodName(spec)) ||
		!strings.Contains(exec, "chown -R 10001:10001 "+RepoMount) ||
		!strings.Contains(exec, "chmod -R a+rX "+RepoMount) {
		t.Errorf("the fifth apply runs %q, want a chown and chmod of the copied tree", exec)
	}
	if argv := plan.Apply[9].Argv; !slices.Contains(argv, "delete") || !slices.Contains(argv, "pod") || !slices.Contains(argv, syncPodName(spec)) {
		t.Errorf("the sixth apply runs %v, want the sync pod %q removed", argv, syncPodName(spec))
	}

	var outClaim Claim
	if err := json.Unmarshal(plan.Apply[12].Stdin, &outClaim); err != nil {
		t.Fatalf("the seventh apply is not a document: %v", err)
	}
	if outClaim.Metadata.Name != OutClaimName(spec) {
		t.Errorf("the seventh apply is the claim %q, want the output claim %q", outClaim.Metadata.Name, OutClaimName(spec))
	}
	if string(plan.Apply[14].Stdin) != string(plan.Job.JSON()) {
		t.Errorf("the last apply does not carry the rendered Job document")
	}
}

// TestK8sPlanWaitsOutATerminatingSyncPodBeforeCreate holds the launch to waiting
// for a sync pod an earlier run left terminating: the create fails AlreadyExists
// while the pod is being deleted, and the wait never deletes a live one (gt-6k7wah).
func TestK8sPlanWaitsOutATerminatingSyncPodBeforeCreate(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	createAt := applyDocumentIndex(plan, "Pod", syncPodName(spec))
	if createAt < 1 {
		t.Fatalf("the plan creates the sync pod at apply step %d, want a step before it", createAt)
	}
	wait := plan.Apply[createAt-1].Argv
	if !slices.Contains(wait, "wait") || !slices.Contains(wait, "--for=delete") || !slices.Contains(wait, "--timeout="+syncDeleteTimeout) {
		t.Errorf("the step before the sync pod's create runs %v, want a wait --for=delete with --timeout=%s", wait, syncDeleteTimeout)
	}
	for i, step := range plan.Apply[:createAt] {
		if slices.Contains(step.Argv, "delete") {
			t.Errorf("apply step %d runs %v, which deletes; the launch waits out a terminating sync pod and never deletes one", i, step.Argv)
		}
	}
	if !slices.Contains(wait, "pod/"+syncPodName(spec)) {
		t.Errorf("the wait runs %v, want it to name the pod %q the create document carries", wait, syncPodName(spec))
	}
}

// TestK8sPlanSyncsAMirrorNotTheLiveRepository holds the repo sync to a mirror git
// keeps: a tar of the live repository breaks while a landing writes it (sweep
// 9ef45e87), and a full fetch into an empty repository is OOM-killed in the
// daemon pod (gt-2sylta), so the first launch clones and every later one fetches
// the delta (gt-4dx0su).
func TestK8sPlanSyncsAMirrorNotTheLiveRepository(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	clone, check, fetch := plan.Apply[0], plan.Apply[1], plan.Apply[2]
	if got, want := strings.Join(check.Argv, " "), "git --git-dir "+spec.Snapshot+" rev-parse --verify --quiet HEAD"; got != want || check.Retry || check.SkipWhen != "" {
		t.Errorf("the second apply is %q (retry %v, skip %q), want %q between the clone and the fetch, unretried and skipping nothing", got, check.Retry, check.SkipWhen, want)
	}
	if got, want := strings.Join(clone.Argv, " "), "git clone --mirror --quiet "+spec.RepoDir+" "+spec.Snapshot; got != want || clone.SkipWhen != "already exists and is not an empty directory" {
		t.Errorf("the first apply is %q (SkipWhen %q), want %q skipping only an existing mirror", got, clone.SkipWhen, want)
	}
	if got, want := strings.Join(fetch.Argv, " "), "git -c gc.autoDetach=false -c maintenance.autoDetach=false --git-dir "+spec.Snapshot+" fetch --quiet --force --prune --no-tags --update-shallow "+spec.RepoDir+" +refs/*:refs/*"; got != want || fetch.Retry || fetch.SkipWhen != "" {
		t.Errorf("the third apply is %q (retry %v, skip %q), want %q, unretried and skipping nothing", got, fetch.Retry, fetch.SkipWhen, want)
	}
	for i, step := range plan.Apply {
		if joined := strings.Join(step.Argv, " "); strings.Contains(joined, " cp ") {
			if !strings.Contains(joined, " cp "+spec.Snapshot+"/.") || strings.Contains(joined, spec.RepoDir) {
				t.Errorf("the copy at step %d is %q, want the mirror as its source and never %q", i, joined, spec.RepoDir)
			}
		}
		if strings.Contains(strings.Join(step.Argv, " "), " create ") && i < 3 {
			t.Errorf("the sync pod is created at step %d, before the mirror is ready", i)
		}
	}
	bad := spec
	bad.Snapshot = ""
	if _, err := (Kubernetes{}).Render(bad); err == nil || !strings.Contains(err.Error(), "snapshot") {
		t.Errorf("a spec with no mirror path renders (err %v), want it refused naming the snapshot", err)
	}
}

// TestMirrorCloneStepSkipsOnTheSharedMarker holds the clone step's skip text and
// the exported marker together: a caller judging the step's output tells an
// existing mirror's expected skip from a failed clone by matching
// MirrorCloneSkipText, so the step must skip on the same text (gt-kvm5lp,
// gt-gcz3g7).
func TestMirrorCloneStepSkipsOnTheSharedMarker(t *testing.T) {
	t.Parallel()
	const want = "already exists and is not an empty directory"
	if MirrorCloneSkipText != want {
		t.Errorf("MirrorCloneSkipText is %q, want git's text %q", MirrorCloneSkipText, want)
	}
	plan, err := Kubernetes{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if got := plan.Apply[0].SkipWhen; got != MirrorCloneSkipText {
		t.Errorf("the clone step's SkipWhen is %q, want the shared MirrorCloneSkipText %q", got, MirrorCloneSkipText)
	}
}

// TestK8sOutputClaimIsLabelledAndStaleOnesAreDeleted holds the output claim to a
// label a later launch can find it by, and the launch to removing the rig's other
// output claims: a run abandoned by a replaced daemon never tears its claim down
// (gt-2zl428).
func TestK8sOutputClaimIsLabelledAndStaleOnesAreDeleted(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	claimAt := applyDocumentIndex(plan, "PersistentVolumeClaim", OutClaimName(spec))
	var out Claim
	if err := json.Unmarshal(plan.Apply[claimAt].Stdin, &out); err != nil {
		t.Fatalf("the output claim apply is not a document: %v", err)
	}
	want := map[string]string{"gt.dev/kind": "sweep-out", "gt.dev/rig": rigLabelValue(spec.Rig), runLabelKey: runLabelValue(spec.RunID)}
	if !maps.Equal(out.Metadata.Labels, want) {
		t.Errorf("the output claim's labels are %v, want %v", out.Metadata.Labels, want)
	}
	selector := "gt.dev/kind=sweep-out,gt.dev/rig=" + spec.Rig + ",gt.dev/run!=" + runLabelValue(spec.RunID)
	for off, tail := range map[int]string{
		2: "delete persistentvolumeclaim -l " + selector + " --ignore-not-found --wait=false",
		1: "delete persistentvolumeclaim " + OutClaimName(spec) + " --ignore-not-found --timeout=" + syncDeleteTimeout,
	} {
		if got := strings.Join(plan.Apply[claimAt-off].Argv, " "); !strings.HasSuffix(got, tail) {
			t.Errorf("apply step %d runs %q, want it to end %q", claimAt-off, got, tail)
		}
	}
	for _, name := range []string{RepoClaimName(spec.Rig), CacheClaimName(spec.Rig)} {
		var c Claim
		if err := json.Unmarshal(plan.Apply[applyDocumentIndex(plan, "PersistentVolumeClaim", name)].Stdin, &c); err != nil || len(c.Metadata.Labels) != 0 {
			t.Errorf("claim %s carries labels %v (%v), want none: the selector must never reach it", name, c.Metadata.Labels, err)
		}
	}
}

// TestSyncPodHasNoServiceAccountToken holds the sync pod to no API access: it
// runs as root to chown the copy, so the default service-account token mounted
// into it would be a root token.
func TestSyncPodHasNoServiceAccountToken(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	pod := syncPodFromPlan(t, plan, spec)
	if pod.Spec.AutomountServiceAccountToken == nil {
		t.Fatalf("the sync pod renders no automountServiceAccountToken, so the cluster's default token is mounted into a root pod")
	}
	if *pod.Spec.AutomountServiceAccountToken {
		t.Errorf("the sync pod's automountServiceAccountToken is true; it needs no API access")
	}
}

// TestHelperPodsEndWithoutTheDefaultGrace holds the reader and sync pods to a
// one-second termination grace: they sleep, and sleep ignores SIGTERM, so
// without it every delete waits out the default 30 seconds before the SIGKILL
// (gt-e43ylr). The Job's pod template keeps the cluster default.
func TestHelperPodsEndWithoutTheDefaultGrace(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if plan.Poll == nil || len(plan.Poll.Collect) == 0 {
		t.Fatal("the Kubernetes plan renders no reader pod")
	}
	var reader Pod
	if err := json.Unmarshal(plan.Poll.Collect[0].Stdin, &reader); err != nil {
		t.Fatalf("the reader apply is not a document: %v", err)
	}
	for _, tc := range []struct {
		name string
		pod  Pod
	}{
		{name: "reader", pod: reader},
		{name: "sync", pod: syncPodFromPlan(t, plan, spec)},
	} {
		if tc.pod.Spec.TerminationGracePeriodSeconds == nil {
			t.Errorf("the %s pod renders no terminationGracePeriodSeconds, so its delete waits out the default 30 seconds", tc.name)
			continue
		}
		if got := *tc.pod.Spec.TerminationGracePeriodSeconds; got != 1 {
			t.Errorf("the %s pod's terminationGracePeriodSeconds is %d, want 1: its sleep does not exit on SIGTERM", tc.name, got)
		}
	}
	if got := plan.Job.Spec.Template.Spec.TerminationGracePeriodSeconds; got != nil {
		t.Errorf("the Job's pod template renders terminationGracePeriodSeconds %d, want none: the runner pod keeps the cluster default", *got)
	}
}

// TestSyncGuardRefusalNamesTheRunningJob: a Job of the rig that has not ended is
// refused as an *ActiveJob that carries its name, so the daemon can tell this
// run's own Job, which it adopts, from another run's, which it waits on. A
// listing with no such Job passes.
func TestSyncGuardRefusalNamesTheRunningJob(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	guard := plan.Guards[0]
	const running = "gt-sweep-gastown-deadbeef-otherrun"

	err = guard.Refuse([]byte(running + " \n" + "gt-sweep-gastown-cafe0000-done Complete\n"))
	var active *ActiveJob
	if !errors.As(err, &active) {
		t.Fatalf("Refuse = %v, want an *ActiveJob", err)
	}
	if active.Name != running {
		t.Errorf("ActiveJob names %q, want the running Job %q", active.Name, running)
	}
	if want := "sweep job " + running + " has not ended"; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("Error() = %q, want it to keep the refusal sentence %q", err.Error(), want)
	}

	if err := guard.Refuse([]byte("gt-sweep-gastown-cafe0000-done Complete\n")); err != nil {
		t.Errorf("Refuse with only an ended Job = %v, want it to pass", err)
	}
}

// TestSyncGuardReadsConditionsNotCount holds the refusal before the repo claim
// is written to the name prefix and the condition types, not to a label or a
// condition count: every Job is listed, only this rig's names are read, and a
// Job is ended when any true condition is Complete or Failed, whatever other
// types the cluster lists beside it and in whatever order.
func TestSyncGuardReadsConditionsNotCount(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	// The Jobs guard comes first and the priority preflight second.
	if len(plan.Guards) != 2 {
		t.Fatalf("the plan renders %d guards, want the Jobs listing and the priority preflight", len(plan.Guards))
	}
	guard := plan.Guards[0]
	if !slices.Contains(guard.Step.Argv, "get") || !slices.Contains(guard.Step.Argv, "jobs") {
		t.Errorf("the guard runs %v, want a listing of the Jobs", guard.Step.Argv)
	}
	if slices.Contains(guard.Step.Argv, "-l") {
		t.Errorf("the guard runs %v, want an unlabelled listing: a run that lost its labels still reads the claim", guard.Step.Argv)
	}
	if selector := sweepJobSelector(spec); !selector(plan.Job.Metadata.Name) {
		t.Errorf("the guard's selector does not count the Job name the renderer made, %q", plan.Job.Metadata.Name)
	}

	for _, tc := range []struct {
		name    string
		listing string
		refused string
	}{
		{name: "an unlabelled running Job", listing: "gt-sweep-gastown-deadbeef-otherrun\n", refused: "gt-sweep-gastown-deadbeef-otherrun"},
		{name: "a true condition neither ended type", listing: "gt-sweep-gastown-deadbeef-otherrun Suspended\n", refused: "gt-sweep-gastown-deadbeef-otherrun"},
		{name: "three condition types ending in Failed", listing: "gt-sweep-gastown-deadbeef-run SuccessCriteriaMet FailureTarget Failed\n", refused: ""},
		{name: "three condition types holding Complete", listing: "gt-sweep-gastown-deadbeef-run SuccessCriteriaMet Complete FailureTarget\n", refused: ""},
		{name: "another rig's running Job", listing: "gt-sweep-otherrig-deadbeef-otherrun\n", refused: ""},
		{name: "an empty listing", listing: "", refused: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := guard.Refuse([]byte(tc.listing))
			if tc.refused == "" {
				if err != nil {
					t.Errorf("Refuse(%q) = %v, want it to pass", tc.listing, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refused) {
				t.Errorf("Refuse(%q) = %v, want it refused naming %q", tc.listing, err, tc.refused)
			}
		})
	}

	pod := syncPodFromPlan(t, plan, spec)
	if pod.Metadata.Labels[runLabelKey] != runLabelValue(spec.RunID) {
		t.Errorf("the sync pod's labels are %v, want %q=%q so its own run's teardown selects it",
			pod.Metadata.Labels, runLabelKey, runLabelValue(spec.RunID))
	}
	if len(pod.Spec.Containers) != 1 {
		t.Fatalf("the sync pod renders %d containers, want one", len(pod.Spec.Containers))
	}
	command := pod.Spec.Containers[0].Command
	if len(command) < 3 || command[0] != "sh" || command[1] != "-c" {
		t.Fatalf("the sync pod's command is %v, want a shell script", command)
	}
	if want := "find " + RepoMount + " -mindepth 1 -delete"; !strings.HasPrefix(command[2], want) {
		t.Errorf("the sync pod's script is %q, want it to start by clearing the claim with %q so no stale object survives the copy", command[2], want)
	}
}

// TestSyncGuardIgnoresAnotherRigWhoseNameExtendsThisOne holds the guard to the
// rig that rendered the Job: "gastown-x" beside "gastown" makes Job names that
// start with "gt-sweep-gastown-", so a plain prefix match made the gastown run
// refuse on a gastown-x sweep's Job. The Job's own rendered name is the listing
// line, so the match is read from the name the renderer makes, not a literal.
func TestSyncGuardIgnoresAnotherRigWhoseNameExtendsThisOne(t *testing.T) {
	t.Parallel()
	short := goldenSpec()
	extended := goldenSpec()
	extended.Rig = short.Rig + "-x"

	shortPlan, err := Kubernetes{}.Render(short)
	if err != nil {
		t.Fatalf("rendering rig %q: %v", short.Rig, err)
	}
	extendedPlan, err := Kubernetes{}.Render(extended)
	if err != nil {
		t.Fatalf("rendering rig %q: %v", extended.Rig, err)
	}
	shortJob := shortPlan.Job.Metadata.Name
	extendedJob := extendedPlan.Job.Metadata.Name

	if err := shortPlan.Guards[0].Refuse([]byte(extendedJob + "\n")); err != nil {
		t.Errorf("the guard for rig %q refused on the running Job %q of rig %q: %v", short.Rig, extendedJob, extended.Rig, err)
	}
	if err := extendedPlan.Guards[0].Refuse([]byte(extendedJob + "\n")); err == nil || !strings.Contains(err.Error(), extendedJob) {
		t.Errorf("the guard for rig %q on its own running Job %q = %v, want it refused and named", extended.Rig, extendedJob, err)
	}
	if err := shortPlan.Guards[0].Refuse([]byte(shortJob + "\n")); err == nil || !strings.Contains(err.Error(), shortJob) {
		t.Errorf("the guard for rig %q on its own running Job %q = %v, want it refused and named", short.Rig, shortJob, err)
	}
}

// TestSyncGuardSelectorIsBuiltFromTheRenderedJobName holds the guard's match to
// the name the Job renderer makes: the run being rendered is counted, another
// run of the same rig is counted by its own rendered name, and a rig the
// renderer sanitises is matched by the name it rendered rather than the rig as
// written.
func TestSyncGuardSelectorIsBuiltFromTheRenderedJobName(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	rendered := plan.Job.Metadata.Name
	if stem := sweepJobStem(spec); !strings.HasPrefix(rendered, stem+"-") {
		t.Errorf("the guard's stem %q is not the head of the Job name the renderer made, %q: the stem must come from the rendered name", stem, rendered)
	}
	if err := plan.Guards[0].Refuse([]byte(rendered + "\n")); err == nil || !strings.Contains(err.Error(), rendered) {
		t.Errorf("the guard on the rendered Job name %q = %v, want it refused as this rig's running Job", rendered, err)
	}

	other := spec
	other.SHA = strings.Repeat("ab", 20)
	other.RunID = "another-run"
	otherPlan, err := Kubernetes{}.Render(other)
	if err != nil {
		t.Fatalf("rendering a second run of the rig: %v", err)
	}
	otherRendered := otherPlan.Job.Metadata.Name
	if otherRendered == rendered {
		t.Fatalf("two runs of the rig render the same Job name %q", otherRendered)
	}
	if err := plan.Guards[0].Refuse([]byte(otherRendered + "\n")); err == nil || !strings.Contains(err.Error(), otherRendered) {
		t.Errorf("the guard on another run's rendered name %q = %v, want it refused: every run of the rig reads the one repo claim", otherRendered, err)
	}

	t.Run("a rig the renderer sanitises", func(t *testing.T) {
		t.Parallel()
		sanitised := goldenSpec()
		sanitised.Rig = "Gastown"
		sanitisedPlan, err := Kubernetes{}.Render(sanitised)
		if err != nil {
			t.Fatalf("rendering rig %q: %v", sanitised.Rig, err)
		}
		name := sanitisedPlan.Job.Metadata.Name
		if stem := sweepJobStem(sanitised); !strings.HasPrefix(name, stem+"-") {
			t.Errorf("the guard's stem %q is not the head of the Job name the renderer made for rig %q, %q: a stem built from the rig as written would miss it", stem, sanitised.Rig, name)
		}
		if err := sanitisedPlan.Guards[0].Refuse([]byte(name + "\n")); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("the guard on %q, the name the renderer made for rig %q, = %v, want it refused", name, sanitised.Rig, err)
		}
	})
}

// TestSyncGuardMatchesTruncatedJobNames holds the guard to names the renderer
// cut for length: a long rig, a cut that lands inside the short sha, or a long
// run id leaves the name ending in a digest. A running Job there is still one of
// the rig's and must refuse the run, or the sync rewrites the repo claim under
// it.
func TestSyncGuardMatchesTruncatedJobNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		rig   string
		runID string
	}{
		{name: "a rig that fills the cut", rig: strings.Repeat("rig", 15), runID: "mvv8asko"},
		{name: "a cut inside the short sha", rig: strings.Repeat("rig", 12), runID: "mvv8asko-run"},
		{name: "a run id that overflows the name", rig: "gastown", runID: strings.Repeat("run", 25)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := goldenSpec()
			spec.Rig, spec.RunID = tc.rig, tc.runID
			plan, err := Kubernetes{}.Render(spec)
			if err != nil {
				t.Fatalf("rendering rig %q with run id %q: %v", spec.Rig, spec.RunID, err)
			}
			name := plan.Job.Metadata.Name
			if len(name) != maxNameLength {
				t.Fatalf("the rendered Job name %q is %d characters, want a name cut to %d: this test covers the cut names", name, len(name), maxNameLength)
			}
			if err := plan.Guards[0].Refuse([]byte(name + "\n")); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("the guard on the cut Job name %q = %v, want it refused as this rig's running Job", name, err)
			}

			other := spec
			other.SHA = strings.Repeat("ab", 20)
			other.RunID += "x"
			otherPlan, err := Kubernetes{}.Render(other)
			if err != nil {
				t.Fatalf("rendering a second run of the rig: %v", err)
			}
			otherName := otherPlan.Job.Metadata.Name
			if err := plan.Guards[0].Refuse([]byte(otherName + "\n")); err == nil || !strings.Contains(err.Error(), otherName) {
				t.Errorf("the guard on another run's cut name %q = %v, want it refused: the cut keeps no run part, so every run's name still counts", otherName, err)
			}
		})
	}

	t.Run("a longer rig whose name is also cut", func(t *testing.T) {
		t.Parallel()
		short := goldenSpec()
		short.Rig, short.RunID = strings.Repeat("rig", 12), "mvv8asko-run"
		extended := short
		extended.Rig = short.Rig + "-x"
		shortPlan, err := Kubernetes{}.Render(short)
		if err != nil {
			t.Fatalf("rendering rig %q: %v", short.Rig, err)
		}
		extendedPlan, err := Kubernetes{}.Render(extended)
		if err != nil {
			t.Fatalf("rendering rig %q: %v", extended.Rig, err)
		}
		extendedName := extendedPlan.Job.Metadata.Name
		if err := shortPlan.Guards[0].Refuse([]byte(extendedName + "\n")); err != nil {
			t.Errorf("the guard for rig %q refused on the running Job %q of rig %q: %v", short.Rig, extendedName, extended.Rig, err)
		}
		if err := extendedPlan.Guards[0].Refuse([]byte(extendedName + "\n")); err == nil || !strings.Contains(err.Error(), extendedName) {
			t.Errorf("the guard for rig %q on its own running Job %q = %v, want it refused and named", extended.Rig, extendedName, err)
		}
	})
}

// syncPodFromPlan is the sync pod document among the plan's apply steps.
func syncPodFromPlan(t *testing.T, plan Plan, spec Spec) Pod {
	t.Helper()
	for _, step := range plan.Apply {
		var pod Pod
		if step.Stdin == nil || json.Unmarshal(step.Stdin, &pod) != nil {
			continue
		}
		if pod.Kind == "Pod" && pod.Metadata.Name == syncPodName(spec) {
			return pod
		}
	}
	t.Fatalf("the plan applies no sync pod %q", syncPodName(spec))
	return Pod{}
}

// TestSweepReaderRunsAsTheRunnerUser holds the reader pod to the runner's user,
// because a unit log the runner wrote owner-only is otherwise unreadable to the
// copy, and the sync pod to root, where it chowns the tree the host copy leaves
// (gt-axm4r7).
func TestSweepReaderRunsAsTheRunnerUser(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	var reader Pod
	if plan.Poll == nil || len(plan.Poll.Collect) == 0 || json.Unmarshal(plan.Poll.Collect[0].Stdin, &reader) != nil {
		t.Fatal("the plan renders no reader pod, so the run's logs are never copied out")
	}
	for _, tc := range []struct {
		name  string
		pod   Pod
		user  int64
		mount bool
	}{
		{"reader", reader, runnerUser, true},
		{"sync", syncPodFromPlan(t, plan, spec), 0, false},
	} {
		if len(tc.pod.Spec.Containers) != 1 {
			t.Fatalf("the %s pod renders %d containers, want one", tc.name, len(tc.pod.Spec.Containers))
		}
		c := tc.pod.Spec.Containers[0]
		if sc := c.SecurityContext; sc == nil || sc.RunAsUser == nil || *sc.RunAsUser != tc.user ||
			sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
			t.Errorf("the %s container's securityContext is %+v, want user %d with escalation refused", tc.name, c.SecurityContext, tc.user)
		}
		if tc.mount {
			if want := (VolumeMount{Name: outVolume, MountPath: OutputDir, ReadOnly: true}); !slices.Equal(c.VolumeMounts, []VolumeMount{want}) {
				t.Errorf("the reader's mounts = %+v, want the claim read-only at %s", c.VolumeMounts, OutputDir)
			}
		}
	}
}

// TestK8sPollCopiesTheResultOutOfTheClaim holds the copy-out to its reader: the
// reader pod mounts the output claim read-only at the runner's output directory,
// it ends at its deadline, and the copy lands result.json in the host directory
// the caller reads from.
func TestK8sPollCopiesTheResultOutOfTheClaim(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if plan.Poll == nil {
		t.Fatal("the Kubernetes plan renders no poll; a result left on the claim is never copied out")
	}
	var pod Pod
	if err := json.Unmarshal(plan.Poll.Collect[0].Stdin, &pod); err != nil {
		t.Fatalf("the reader apply is not a document: %v", err)
	}
	if pod.Metadata.Name != readerName(spec) || pod.Kind != "Pod" {
		t.Errorf("the reader is a %s %q, want the pod %q", pod.Kind, pod.Metadata.Name, readerName(spec))
	}
	if pod.Spec.ActiveDeadlineSeconds == nil || *pod.Spec.ActiveDeadlineSeconds != readerLifetimeSeconds {
		t.Errorf("the reader's deadline is %v, want %d seconds so it ends whether or not teardown ran", pod.Spec.ActiveDeadlineSeconds, readerLifetimeSeconds)
	}
	if pod.Spec.PriorityClassName != PriorityClass {
		t.Errorf("the reader runs at priority %q, want the CI class %q", pod.Spec.PriorityClassName, PriorityClass)
	}
	if len(pod.Spec.Containers) != 1 || pod.Spec.Containers[0].Name != readerContainerName {
		t.Fatalf("the reader renders containers %+v, want the one %q container", pod.Spec.Containers, readerContainerName)
	}
	reader := pod.Spec.Containers[0]
	if reader.Resources == nil || reader.Resources.Limits == (ResourceList{}) || reader.Resources.Requests != reader.Resources.Limits {
		t.Errorf("the reader's resources are %+v, want a bounded share with requests equal to limits", reader.Resources)
	}
	if reader.SecurityContext == nil || reader.SecurityContext.AllowPrivilegeEscalation == nil || *reader.SecurityContext.AllowPrivilegeEscalation {
		t.Errorf("the reader's security context is %+v, want privilege escalation refused", reader.SecurityContext)
	}
	if !slices.Equal(reader.Command, []string{"sleep", strconv.Itoa(readerLifetimeSeconds)}) {
		t.Errorf("the reader runs %v, want a sleep that holds it for the copy", reader.Command)
	}
	if want := (VolumeMount{Name: outVolume, MountPath: OutputDir, ReadOnly: true}); !slices.Equal(reader.VolumeMounts, []VolumeMount{want}) {
		t.Errorf("the reader's mounts = %+v, want the claim read-only at %s", reader.VolumeMounts, OutputDir)
	}
	if len(pod.Spec.Volumes) != 1 || pod.Spec.Volumes[0].PersistentVolumeClaim == nil ||
		pod.Spec.Volumes[0].PersistentVolumeClaim.ClaimName != OutClaimName(spec) ||
		!pod.Spec.Volumes[0].PersistentVolumeClaim.ReadOnly {
		t.Errorf("the reader's volumes = %+v, want only the output claim, read-only", pod.Spec.Volumes)
	}

	if len(plan.Poll.Collect) != 5 {
		t.Fatalf("the copy renders %d steps, want the reader's apply, its readiness wait, the result copy, the logs copy and the cache trim copy", len(plan.Poll.Collect))
	}
	dst := filepath.Join(spec.OutDir, ResultFileName)
	if cp := plan.Poll.Collect[2].Argv; !slices.Contains(cp, "cp") || !slices.Contains(cp, readerName(spec)+":"+OutputDir+"/"+ResultFileName) || cp[len(cp)-1] != dst {
		t.Errorf("the copy runs %v, want the result copied from the reader into %q", cp, dst)
	}
	if got := plan.Poll.Status.Argv; !slices.Contains(got, "get") || !slices.Contains(got, "job") || !slices.Contains(got, plan.Job.Metadata.Name) {
		t.Errorf("the status reads %v, want the Job's status", got)
	}
}

// TestK8sCollectCopiesTheLogsDirectory holds the per-unit logs to the same
// reader: the whole /out/logs directory is copied into the run's host directory
// after result.json, and removed from the claim only after that copy, so a RED
// summary's log path resolves on the host (gt-4lj2q).
func TestK8sCollectCopiesTheLogsDirectory(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if plan.Poll == nil {
		t.Fatal("the Kubernetes plan renders no poll; the run's logs are never copied out")
	}
	if len(plan.Poll.Collect) < 4 {
		t.Fatalf("the copy renders %d steps, want the logs copy after the result copy: %+v", len(plan.Poll.Collect), plan.Poll.Collect)
	}
	src := readerName(spec) + ":" + OutputDir + "/" + LogsDirName
	dst := filepath.Join(spec.OutDir, LogsDirName)
	at := slices.IndexFunc(plan.Poll.Collect, func(step Step) bool {
		return slices.Contains(step.Argv, "cp") && slices.Contains(step.Argv, src) && step.Argv[len(step.Argv)-1] == dst
	})
	if at < 0 {
		t.Fatalf("the copy steps %+v hold no kubectl cp of %s into %q", plan.Poll.Collect, src, dst)
	}
	resultCopy := slices.IndexFunc(plan.Poll.Collect, func(step Step) bool {
		return slices.Contains(step.Argv, "cp") && slices.Contains(step.Argv, readerName(spec)+":"+OutputDir+"/"+ResultFileName)
	})
	if resultCopy < 0 {
		t.Fatalf("the copy steps %+v hold no kubectl cp of %s", plan.Poll.Collect, ResultFileName)
	}
	if at < resultCopy {
		t.Errorf("the logs copy is step %d, before the result copy at %d; the result decides whether the run ended", at, resultCopy)
	}
	logsCopy := plan.Poll.Collect[at]
	if !logsCopy.MissingSource([]byte("error: tar: " + OutputDir + "/" + LogsDirName + ": Cannot stat: No such file or directory\n")) {
		t.Error("the logs copy does not tolerate an absent /out/logs; a run that wrote no logs would be RED")
	}
	if logsCopy.MissingSource([]byte("error: open /root/.kube/config: no such file or directory\n")) {
		t.Error("the logs copy tolerates another file's absence; that failure would not RED the run")
	}
}

// TestK8sCollectCopiesTheCacheTrimRecord holds the cache trim record to the same
// reader: cache-trim.json is copied into the run's host directory after the logs
// copy, so the daemon reads the cache over-cap record on the host. A run that
// ended under its cap leaves no record, and that absence is not a failure.
func TestK8sCollectCopiesTheCacheTrimRecord(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if plan.Poll == nil {
		t.Fatal("the Kubernetes plan renders no poll; the run's cache trim record is never copied out")
	}
	src := readerName(spec) + ":" + OutputDir + "/" + CacheTrimFileName
	dst := filepath.Join(spec.OutDir, CacheTrimFileName)
	at := slices.IndexFunc(plan.Poll.Collect, func(step Step) bool {
		return slices.Contains(step.Argv, "cp") && slices.Contains(step.Argv, src) && step.Argv[len(step.Argv)-1] == dst
	})
	if at < 0 {
		t.Fatalf("the copy steps %+v hold no kubectl cp of %s into %q", plan.Poll.Collect, src, dst)
	}
	logsCopy := slices.IndexFunc(plan.Poll.Collect, func(step Step) bool {
		return slices.Contains(step.Argv, "cp") && slices.Contains(step.Argv, readerName(spec)+":"+OutputDir+"/"+LogsDirName)
	})
	if logsCopy < 0 {
		t.Fatalf("the copy steps %+v hold no kubectl cp of %s", plan.Poll.Collect, LogsDirName)
	}
	if at < logsCopy {
		t.Errorf("the cache trim copy is step %d, before the logs copy at %d", at, logsCopy)
	}
	trimCopy := plan.Poll.Collect[at]
	if !trimCopy.MissingSource([]byte("error: tar: " + OutputDir + "/" + CacheTrimFileName + ": Cannot stat: No such file or directory\n")) {
		t.Error("the cache trim copy does not tolerate an absent cache-trim.json; a run that ended under its cap would be RED")
	}
	if trimCopy.MissingSource([]byte("error: open /root/.kube/config: no such file or directory\n")) {
		t.Error("the cache trim copy tolerates another file's absence; that failure would not RED the run")
	}
}

// TestK8sPollEndedIsTrueOnlyOnAnEndedJob reads the Job's status output: a run
// with no true condition is still going, and Complete or Failed ends it whichever
// way it went.
func TestK8sPollEndedIsTrueOnlyOnAnEndedJob(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		stdout string
		want   bool
	}{
		{"still running", "", false},
		{"complete", "Complete", true},
		{"failed", "Failed", true},
		{"failed with a trailing newline", "Failed\n", true},
		{"a condition that is not an end", "Suspended", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := jobEnded([]byte(tc.stdout)); got != tc.want {
				t.Errorf("jobEnded(%q) = %v, want %v", tc.stdout, got, tc.want)
			}
		})
	}
}

// TestK8sRunnerEnded reads the run pod's runner exit codes: a terminated
// runner's exit code ends the run, and an empty or non-integer reading does not.
func TestK8sRunnerEnded(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		stdout string
		want   bool
	}{
		{"the runner is waiting or running", "", false},
		{"a blank reading", "\n", false},
		{"a clean exit", "0", true},
		{"a failed exit", "1", true},
		{"a signal exit", "137", true},
		{"a clean exit with a trailing newline", "0\n", true},
		{"several fields", "0 1", true},
		{"an unreadable field", "x", false},
		{"a field that only starts like a number", "0x", false},
		{"a signed field is not an exit code", "-1", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := runnerEnded([]byte(tc.stdout)); got != tc.want {
				t.Errorf("runnerEnded(%q) = %v, want %v", tc.stdout, got, tc.want)
			}
		})
	}
}

// TestK8sPlanReadsTheRunnerContainerToo holds the poll to both reads: the Job's
// conditions as before, and the run pod's runner container beside them, so a
// runner that has exited ends the run even while a live sidecar leaves the Job
// reading Running.
func TestK8sPlanReadsTheRunnerContainerToo(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	spec.Namespace = "gt-sweeps"
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if plan.Poll == nil || plan.Poll.RunnerStatus == nil {
		t.Fatal("the poll carries no runner status step; a runner that exits with the Job still Running is never read")
	}
	prefix := kubectlArgv(spec)
	want := []string{"get", "pods", "-l", "job-name=" + JobName(spec), "-o", `jsonpath={.items[*].status.containerStatuses[?(@.name=="runner")].state.terminated.exitCode}`}
	if got := plan.Poll.RunnerStatus.Argv; len(got) < len(prefix) || !slices.Equal(got[:len(prefix)], prefix) || !slices.Equal(got[len(prefix):], want) {
		t.Errorf("the runner status runs %v, want the plan's kubectl prefix followed by %v", got, want)
	}
	if plan.Poll.RunnerEnded == nil || !plan.Poll.RunnerEnded([]byte("0")) || plan.Poll.RunnerEnded([]byte("")) {
		t.Error("RunnerEnded does not end on a terminated runner's exit code and only then")
	}
	if got, wantStatus := plan.Poll.Status.Argv, kubectlArgv(spec, "get", "job", JobName(spec), "-o", `jsonpath={.status.conditions[?(@.status=="True")].type}`); !slices.Equal(got, wantStatus) {
		t.Errorf("the status step runs %v, want the Job's conditions %v", got, wantStatus)
	}
	if plan.Poll.Ended == nil || !plan.Poll.Ended([]byte("Complete")) {
		t.Error("Ended does not report Complete as the end of the Job")
	}
	docker, err := Docker{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering the golden spec on docker: %v", err)
	}
	if docker.Poll != nil && docker.Poll.RunnerStatus != nil {
		t.Errorf("a plan with no Job carries the runner status %v", docker.Poll.RunnerStatus.Argv)
	}
}

// TestKubernetesProgress holds the progress read to the Job's runner container:
// the exec names the Job from the plan's own name, cats progress.json out of the
// runner's output directory, and runs with no shell. A plan with no poll has no
// progress step.
func TestKubernetesProgress(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	spec.Namespace = "gt-sweeps"
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if plan.Poll == nil || plan.Poll.Progress == nil {
		t.Fatal("the Kubernetes plan renders no progress step; the tier running now cannot be read while the Job runs")
	}
	want := []string{"kubectl", "--context", spec.Context, "-n", spec.Namespace, "exec", "job/" + plan.Job.Metadata.Name, "-c", "runner", "--", "cat", "/out/progress.json"}
	if got := plan.Poll.Progress.Argv; !slices.Equal(got, want) {
		t.Errorf("the progress step runs %v, want %v", got, want)
	}

	docker, err := Docker{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering the golden spec on docker: %v", err)
	}
	if docker.Poll != nil && docker.Poll.Progress != nil {
		t.Errorf("a plan with no poll renders a progress step %v; it must render none", docker.Poll.Progress.Argv)
	}
}

// TestDindCgroupStepMemory: only a Dind Spec's plan reads the sidecar's cgroup,
// and the step prints the memory files the parser reads while the Job runs.
func TestDindCgroupStepMemory(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	spec.Namespace = "gt-sweeps"
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	if plan.Poll == nil || plan.Poll.Sidecar == nil {
		t.Fatal("a Dind plan renders no sidecar step; the sidecar's throttling cannot be read while the Job runs")
	}
	want := []string{"kubectl", "--context", spec.Context, "-n", spec.Namespace, "exec", "job/" + plan.Job.Metadata.Name, "-c", "dind", "--", "sh", "-c", `cat /sys/fs/cgroup/cpu.stat; cat /sys/fs/cgroup/memory.peak 2>/dev/null; [ -r /sys/fs/cgroup/memory.current ] && echo "memory_current $(cat /sys/fs/cgroup/memory.current)"; cat /sys/fs/cgroup/memory.events 2>/dev/null; true`}
	if got := plan.Poll.Sidecar.Argv; !slices.Equal(got, want) {
		t.Errorf("the sidecar step runs %v, want %v", got, want)
	}

	spec.Dind = false
	plan, err = Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the spec with no dind: %v", err)
	}
	if plan.Poll != nil && plan.Poll.Sidecar != nil {
		t.Errorf("a spec with no dind renders a sidecar step %v; it must render none", plan.Poll.Sidecar.Argv)
	}

	docker, err := Docker{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering the golden spec on docker: %v", err)
	}
	if docker.Poll != nil && docker.Poll.Sidecar != nil {
		t.Errorf("the docker plan renders a sidecar step %v; it renders no poll", docker.Poll.Sidecar.Argv)
	}
}

// containerNamed returns the pod's container called name, init container or
// regular one.
func containerNamed(job *Job, name string) (Container, bool) {
	pod := job.Spec.Template.Spec
	for _, containers := range [][]Container{pod.InitContainers, pod.Containers} {
		for _, container := range containers {
			if container.Name == name {
				return container, true
			}
		}
	}
	return Container{}, false
}

// privilegedContainers returns the names of the pod's privileged containers, in
// the order the pod lists them, its init containers first.
func privilegedContainers(job *Job) []string {
	var names []string
	pod := job.Spec.Template.Spec
	for _, containers := range [][]Container{pod.InitContainers, pod.Containers} {
		for _, container := range containers {
			if container.SecurityContext != nil && container.SecurityContext.Privileged {
				names = append(names, container.Name)
			}
		}
	}
	return names
}

// volumeMountNamed returns the runner's mount of the volume called name.
func volumeMountNamed(job *Job, name string) (VolumeMount, bool) {
	runner, ok := containerNamed(job, runnerContainerName)
	if !ok {
		return VolumeMount{}, false
	}
	for _, mount := range runner.VolumeMounts {
		if mount.Name == name {
			return mount, true
		}
	}
	return VolumeMount{}, false
}

// The runner container names the sweep-run binary, so the pod does not start the
// image's default bash and finish with no result. It runs as the unprivileged
// polecat user with no root of its own, and the pod shares one process namespace,
// whose root pause process reaps the orphans the tests kill and is the other
// user's pid 1. Removing the command, the user or the shared namespace turns this
// red, as it does the golden; running the runner as root does too, because it
// would sit beside the privileged dind sidecar in that namespace.
func TestK8sRunnerCommandUserAndSharedProcessNamespace(t *testing.T) {
	t.Parallel()
	plan, err := Kubernetes{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering: %v", err)
	}
	runner, ok := containerNamed(plan.Job, runnerContainerName)
	if !ok {
		t.Fatalf("the Job renders no %q container", runnerContainerName)
	}
	if !slices.Equal(runner.Command, []string{RunnerCommand}) {
		t.Errorf("runner container command = %q, want [%q]", runner.Command, RunnerCommand)
	}
	if runner.SecurityContext == nil || runner.SecurityContext.RunAsUser == nil || *runner.SecurityContext.RunAsUser != 10001 {
		t.Errorf("runner security context = %+v, want runAsUser 10001 and never root", runner.SecurityContext)
	}
	pod := plan.Job.Spec.Template.Spec
	if pod.ShareProcessNamespace == nil || !*pod.ShareProcessNamespace {
		t.Error("the pod does not share its process namespace: killed grandchildren would stay zombies")
	}
}

// The runner container turns the testcontainers reaper off, as the Docker one does.
func TestK8sRunnerDisablesTheTestcontainersReaper(t *testing.T) {
	t.Parallel()
	plan, err := Kubernetes{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering: %v", err)
	}
	runner, ok := containerNamed(plan.Job, runnerContainerName)
	if !ok {
		t.Fatalf("the Job renders no %q container", runnerContainerName)
	}
	if !slices.Contains(runner.Env, EnvVar{Name: "TESTCONTAINERS_RYUK_DISABLED", Value: "true"}) {
		t.Errorf("runner env does not disable the reaper")
	}
}

// TestK8sRunnerSetsDoltInitConcurrency pins the integration tier's test-Dolt
// init pool: the runner sets GT_TEST_DOLT_INIT_CONCURRENCY to 8, the scheduler
// town slot count the Makefile's test-integration targets also pass, so package
// beads does not fall back to its default of 4. The variable is set exactly
// once, so a later edit cannot hand the tier two values.
func TestK8sRunnerSetsDoltInitConcurrency(t *testing.T) {
	t.Parallel()
	plan, err := Kubernetes{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering: %v", err)
	}
	runner, ok := containerNamed(plan.Job, runnerContainerName)
	if !ok {
		t.Fatalf("the Job renders no %q container", runnerContainerName)
	}
	const (
		envName = "GT_TEST_DOLT_INIT_CONCURRENCY"
		want    = "8"
	)
	var values []string
	for _, variable := range runner.Env {
		if variable.Name == envName {
			values = append(values, variable.Value)
		}
	}
	if len(values) != 1 || values[0] != want {
		t.Errorf("runner env sets %s on %d entries, want exactly one entry with value %q", envName, len(values), want)
	}
}

// The Kubernetes sidecar has the pod's network and pulls the test images itself,
// so the Job renders no seed volume, claim or init container; adding a seed to one
// backend without the other is a decision this test makes visible.
func TestK8sJobRendersNoSeedStep(t *testing.T) {
	t.Parallel()
	plan, err := Kubernetes{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering: %v", err)
	}
	if strings.Contains(string(plan.Job.JSON()), SeedVolume) {
		t.Error("the Job mentions the seed volume: the Kubernetes sidecar pulls its images and needs none")
	}
}

// TestK8sCacheClaimIsAppliedBeforeTheJobAndNeverTornDown holds the cache claim to
// its life: it is applied, as a ReadWriteOnce claim, before the Job that mounts
// it, and no step of the run removes it, so the caches stay warm for the next sweep.
func TestK8sCacheClaimIsAppliedBeforeTheJobAndNeverTornDown(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	claimAt := applyDocumentIndex(plan, "PersistentVolumeClaim", CacheClaimName(spec.Rig))
	jobAt := applyDocumentIndex(plan, "Job", plan.Job.Metadata.Name)
	if claimAt < 0 {
		t.Fatalf("the plan applies no claim named %q", CacheClaimName(spec.Rig))
	}
	if jobAt < 0 {
		t.Fatalf("the plan applies no Job named %q", plan.Job.Metadata.Name)
	}
	if claimAt > jobAt {
		t.Errorf("the cache claim is applied at step %d, after the Job at step %d", claimAt, jobAt)
	}

	var claim Claim
	if err := json.Unmarshal(plan.Apply[claimAt].Stdin, &claim); err != nil {
		t.Fatalf("the cache claim apply is not a document: %v", err)
	}
	if !slices.Equal(claim.Spec.AccessModes, []string{"ReadWriteOnce"}) {
		t.Errorf("the cache claim's access modes are %v, want one read-write mount", claim.Spec.AccessModes)
	}
	if got := claim.Spec.Resources.Requests["storage"]; got != cacheClaimStorage {
		t.Errorf("the cache claim requests storage %q, want %q", got, cacheClaimStorage)
	}

	// No step of the plan may name the cache claim in its argv, so no teardown,
	// poll or guard removes it.
	steps := append([]Step{plan.Poll.Status, plan.Guards[0].Step}, plan.Poll.Collect...)
	steps = append(steps, plan.Steps...)
	for _, step := range steps {
		if slices.Contains(step.Argv, CacheClaimName(spec.Rig)) {
			t.Errorf("step %v names the cache claim %q, which must never be removed", step.Argv, CacheClaimName(spec.Rig))
		}
	}
}

// TestK8sRunnerMountsTheCacheAndSetsTheGoCacheEnv holds the runner to the rig's
// cache: the claim is mounted read-write at /var/cache/gt-sweep, and GOCACHE and
// GOMODCACHE point under that mount, so the Go tools keep their caches on the claim
// rather than in the pod's scratch HOME.
func TestK8sRunnerMountsTheCacheAndSetsTheGoCacheEnv(t *testing.T) {
	t.Parallel()
	plan, err := Kubernetes{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering: %v", err)
	}
	runner, ok := containerNamed(plan.Job, runnerContainerName)
	if !ok {
		t.Fatalf("the Job renders no %q container", runnerContainerName)
	}
	var mount VolumeMount
	found := false
	for _, m := range runner.VolumeMounts {
		if m.MountPath == cacheMount {
			mount, found = m, true
		}
	}
	if !found {
		t.Fatalf("the runner mounts nothing at %s: %+v", cacheMount, runner.VolumeMounts)
	}
	if mount.ReadOnly {
		t.Error("the runner mounts the cache read-only: the Go tools write their caches to it")
	}
	var claim string
	for _, volume := range plan.Job.Spec.Template.Spec.Volumes {
		if volume.Name == mount.Name && volume.PersistentVolumeClaim != nil {
			claim = volume.PersistentVolumeClaim.ClaimName
		}
	}
	if claim != CacheClaimName(goldenSpec().Rig) {
		t.Errorf("the cache mount is backed by claim %q, want %q", claim, CacheClaimName(goldenSpec().Rig))
	}
	for _, want := range []EnvVar{
		{Name: "GOCACHE", Value: cacheMount + "/gocache"},
		{Name: "GOMODCACHE", Value: cacheMount + "/gomodcache"},
	} {
		if !slices.Contains(runner.Env, want) {
			t.Errorf("runner env does not set %s=%s", want.Name, want.Value)
		}
	}
}

// TestK8sCacheClaimNameFitsTheObjectRules holds the cache claim to the object rules
// a long rig name would break: its name is a DNS-1123 label of at most 63
// characters and the plan applies the claim under that name, and two rigs a plain
// cut would run together keep their own claims.
func TestK8sCacheClaimNameFitsTheObjectRules(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	spec.Rig = strings.Repeat("Rig_", 20)
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering a spec with a long rig name: %v", err)
	}
	name := CacheClaimName(spec.Rig)
	if len(name) > 63 || !k8sNamePattern.MatchString(name) {
		t.Errorf("the cache claim name %q is not a DNS-1123 label of at most 63 characters", name)
	}
	if applyDocumentIndex(plan, "PersistentVolumeClaim", name) < 0 {
		t.Errorf("the plan applies no claim named %q", name)
	}

	for _, pair := range [][2]string{
		{"a.b", "a-b"},
		{strings.Repeat("rig", 30), strings.Repeat("rig", 30) + "x"},
	} {
		if left, right := CacheClaimName(pair[0]), CacheClaimName(pair[1]); left == right {
			t.Errorf("rigs %q and %q share the cache claim %q", pair[0], pair[1], left)
		}
	}
}

// applyDocumentIndex returns the position of the apply step whose document is an
// object of kind and name, or -1 when the plan applies no such object.
func applyDocumentIndex(plan Plan, kind, name string) int {
	for i, step := range plan.Apply {
		var object struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		}
		if json.Unmarshal(step.Stdin, &object) == nil && object.Kind == kind && object.Metadata.Name == name {
			return i
		}
	}
	return -1
}

// TestSweepJobPullPolicyFollowsTheImageReference holds the Job's containers to the pull policy the
// runner image reference implies: a moving tag pulls, since the node's cached copy is whatever it
// pulled last, and a commit tag leaves the cluster's default. The dind sidecar is pinned by digest,
// so it renders no policy either way.
func TestSweepJobPullPolicyFollowsTheImageReference(t *testing.T) {
	t.Parallel()
	// The installed runner names its image with the commit's buildstamp, appended to the repository
	// inside the registry when one is set. Derive the tag through the producer, so a copied width
	// cannot keep passing here after buildstamp changes.
	stamp, err := buildstamp.Short("0123456789abcdef0123456789abcdef01234567")
	if err != nil {
		t.Fatalf("buildstamp.Short: %v", err)
	}
	tests := []struct {
		name  string
		image string
		want  string
	}{
		{"moving tag", "gastown-polecat:dev", "Always"},
		{"commit tag", "localhost:5001/gastown-polecat:" + stamp, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := goldenSpec()
			spec.Image = tc.image
			plan, err := Kubernetes{}.Render(spec)
			if err != nil {
				t.Fatalf("rendering the spec: %v", err)
			}
			runner, ok := containerNamed(plan.Job, runnerContainerName)
			if !ok {
				t.Fatalf("the Job renders no %q container", runnerContainerName)
			}
			if runner.ImagePullPolicy != tc.want {
				t.Errorf("runner imagePullPolicy = %q, want %q for image %q", runner.ImagePullPolicy, tc.want, tc.image)
			}
			dind, ok := containerNamed(plan.Job, dindContainerName)
			if !ok {
				t.Fatalf("the Job renders no %q sidecar", dindContainerName)
			}
			if dind.ImagePullPolicy != "" {
				t.Errorf("dind imagePullPolicy = %q, want none: %q is a digest", dind.ImagePullPolicy, dind.Image)
			}
			// The policy has to reach the document kubectl applies, not only the struct.
			if got, want := strings.Contains(string(plan.Job.JSON()), `"imagePullPolicy"`), tc.want != ""; got != want {
				t.Errorf("the Job document carries imagePullPolicy = %v, want %v for image %q", got, want, tc.image)
			}
		})
	}
}

// planSteps lists every kubectl step the plan can run, whichever field holds it.
func planSteps(plan Plan) []Step {
	var steps []Step
	if plan.Preflight != nil {
		steps = append(steps, plan.Preflight.Step)
	}
	for _, g := range plan.Guards {
		steps = append(steps, g.Step)
	}
	steps = append(steps, plan.Apply...)
	steps = append(steps, plan.Steps...)
	if plan.Poll != nil {
		steps = append(steps, plan.Poll.Status)
		steps = append(steps, plan.Poll.Collect...)
	}
	return steps
}

// TestK8sPlanNamesTheSweepNamespaceOnEveryCall holds the namespace to the plan:
// every kubectl call that acts on a namespaced object carries -n <namespace>,
// the two cluster-wide listings (-A) carry none, and every document the plan
// applies carries metadata.namespace. A pod's kubectl otherwise acts in the pod's
// own namespace, where the sweep role is not bound (gt-42xdun).
func TestK8sPlanNamesTheSweepNamespaceOnEveryCall(t *testing.T) {
	t.Parallel()
	for _, inCluster := range []bool{true, false} {
		spec := goldenSpec()
		spec.InCluster = inCluster
		spec.Namespace = "gt-sweeps"
		spec.ProtectedNamespaces = []string{"forgejo"}
		plan, err := Kubernetes{}.Render(spec)
		if err != nil {
			t.Fatalf("inCluster=%v: render: %v", inCluster, err)
		}
		steps := planSteps(plan)
		if len(steps) < 15 {
			t.Fatalf("inCluster=%v: only %d steps found, the plan walk is missing some", inCluster, len(steps))
		}
		var clusterWide int
		for _, step := range steps {
			argv := step.Argv
			if argv[0] == "git" && slices.Contains(argv, spec.Snapshot) { // the mirror's three host steps, pinned by TestK8sPlanSyncsAMirrorNotTheLiveRepository
				continue
			}
			if argv[0] != "kubectl" {
				t.Errorf("inCluster=%v: step %v does not run kubectl", inCluster, argv)
				continue
			}
			if slices.Contains(argv, "-A") {
				clusterWide++
				if slices.Contains(argv, "-n") {
					t.Errorf("inCluster=%v: cluster-wide read %v names a namespace", inCluster, argv)
				}
			} else if i := slices.Index(argv, "-n"); i < 0 || i+1 >= len(argv) || argv[i+1] != "gt-sweeps" {
				t.Errorf("inCluster=%v: namespaced call %v does not carry -n gt-sweeps", inCluster, argv)
			}
			if inCluster == slices.Contains(argv, "--context") {
				t.Errorf("inCluster=%v: call %v has the wrong --context", inCluster, argv)
			}
			if len(step.Stdin) > 0 {
				var doc struct {
					Kind     string `json:"kind"`
					Metadata struct {
						Namespace string `json:"namespace"`
					} `json:"metadata"`
				}
				if err := json.Unmarshal(step.Stdin, &doc); err != nil {
					t.Fatalf("inCluster=%v: a document does not parse: %v", inCluster, err)
				}
				if doc.Metadata.Namespace != "gt-sweeps" {
					t.Errorf("inCluster=%v: the applied %s carries metadata.namespace %q, want gt-sweeps", inCluster, doc.Kind, doc.Metadata.Namespace)
				}
			}
		}
		if clusterWide != 2 {
			t.Errorf("inCluster=%v: %d cluster-wide reads, want the capacity listing and the priority listing", inCluster, clusterWide)
		}
		if plan.Job.Metadata.Namespace != "gt-sweeps" {
			t.Errorf("inCluster=%v: the Job carries namespace %q", inCluster, plan.Job.Metadata.Namespace)
		}
	}
}

// TestK8sPlanWithoutANamespaceKeepsTheKubeconfigDefault: a Spec that names none
// renders no -n and no metadata.namespace, as before.
func TestK8sPlanWithoutANamespaceKeepsTheKubeconfigDefault(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	spec.ProtectedNamespaces = []string{"forgejo"}
	plan, err := Kubernetes{}.Render(spec)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	for _, step := range planSteps(plan) {
		if slices.Contains(step.Argv, "-n") || strings.Contains(string(step.Stdin), `"namespace"`) {
			t.Errorf("step %v names a namespace though the Spec has none", step.Argv)
		}
	}
}

// TestReadWordsDropsTheNamespacePair: a guard's failed-read line names the verb
// and resource, not the -n flag or its value.
func TestReadWordsDropsTheNamespacePair(t *testing.T) {
	t.Parallel()
	argv := []string{"kubectl", "-n", "gt-sweeps", "get", "jobs", "-o", "json"}
	if got, want := readWords(argv), "kubectl get jobs"; got != want {
		t.Errorf("readWords(%v) = %q, want %q", argv, got, want)
	}
}
