package cmd

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/deploy/k8s"
	"github.com/steveyegge/gastown/deploy/k8s/sbx"
	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/update"
)

func sbxPlanDeps(t *testing.T, objects []k8s.StaticObject) clusterRenderDeps {
	t.Helper()
	d := clusterRenderDepsAt(t, planTown(t), io.Discard)
	d.renderSbx = func(context.Context, sbx.Inputs) (sbx.Set, error) { return sbx.Set{Objects: objects}, nil }
	return d
}

func sbxPlanFlags() planFlags {
	return planFlags{cluster: clusterSbx, policyKubeconfig: "/policy", applyKubeconfig: "/apply",
		sbx: planSbxInputs{manifests: "/manifest", chart: "/chart", values: "/values"}}
}

func sbxPlanObjects(t *testing.T) []k8s.StaticObject {
	t.Helper()
	objects, err := k8s.SbxStatic()
	if err != nil {
		t.Fatalf("reading the gt-sbx static set: %v", err)
	}
	return objects
}

// sbxPlanKube fails a call with no --kubeconfig, so a read through the operator's
// default cluster is caught; a get records the kubeconfig under its resource, a
// diff answers exit 0 (no difference), and a dry run answers configured in
// kubectl's own form. Every kubectl fake of the plan's tests whose file answers
// configured was read for the diff call and answers it too: the inline runners of
// the dry-run and whole-plan tests, beside planKubectlReading, planKubectlRecording
// (which planKubectl and its variants use) and sbxPlanStatefulSetKube. Fakes that
// return a failed dry run never reach the diff. A forgejo runner get answers
// planRunnerLive's answer and a runner name in another namespace fails the test.
func sbxPlanKube(t planFailer, gets map[string]string) update.RunFunc {
	return func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
		if name != "kubectl" || len(args) < 3 || args[0] != "--kubeconfig" {
			t.Fatalf("kubectl %s %v: a sandbox plan call with no --kubeconfig", name, args)
		}
		switch args[2] {
		case "apply":
			return "deployment.apps/x configured (server dry run)", 0, nil
		case "diff":
			return "", 0, nil
		case "get":
			gets[args[3]] = args[1]
			if live, ok := planRunnerGet(t, name, args); ok {
				return live, 0, nil
			}
			return "", 0, nil
		}
		t.Fatalf("kubectl %v: a sandbox plan makes only dry runs, diffs and gets", args)
		return "", 1, nil
	}
}

// planRunnerGet answers a forgejo runner get with planRunnerLive's answer,
// refusing a runner name in another namespace.
func planRunnerGet(t planFailer, name string, args []string) (string, bool) {
	resource, namespace, ok := planGetOf(name, args)
	if !ok {
		return "", false
	}
	if live, ok := planRunnerLive(t, resource, namespace); ok {
		return live, true
	}
	if _, runner := planRunnerLive(t, resource, planRunnerNamespace); runner {
		t.Fatalf("the plan read %s in namespace %q, which is no forgejo runner object", resource, namespace)
	}
	return "", false
}

// planAnswerKube answers a forgejo runner get through planRunnerGet, wantGet with
// live and fail, and fails any other call in msg.
func planAnswerKube(t planFailer, wantGet []string, live string, fail error, calls *int, msg string) update.RunFunc {
	return func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
		*calls++
		if body, ok := planRunnerGet(t, name, args); ok {
			return body, 0, nil
		}
		if name != "kubectl" || !slices.Equal(args, wantGet) {
			t.Fatalf("kubectl %s %v: %s", name, args, msg)
		}
		return live, 0, fail
	}
}

// planFakeRunnerRead drives a plan fake built with rec through a forgejo runner read: the answer is planRunnerLive's, and a name in gt fails the test.
func planFakeRunnerRead(t *testing.T, fake func(planFailer) update.RunFunc) {
	t.Helper()
	rec, resource := &planFatalRecorder{}, "configmap/forgejo-runner-config"
	want, _ := planRunnerLive(t, resource, planRunnerNamespace)
	out, _, _ := fake(rec)(context.Background(), "", nil, "kubectl", "--kubeconfig", "/apply", "get", resource, "-n", planRunnerNamespace, "--ignore-not-found", "-o", "json")
	if rec.msg != "" || out != want {
		t.Fatalf("the fake refused %q or answered %q, want the unchanged answer", rec.msg, out)
	}
	_, _, _ = fake(rec)(context.Background(), "", nil, "kubectl", "--kubeconfig", "/apply", "get", resource, "-n", "gt", "--ignore-not-found", "-o", "json")
	if rec.msg == "" {
		t.Errorf("a runner name in another namespace did not fail the test")
	}
}

// TestClusterShapeSbxPlanRecordsClusterAndPhases: plan.json records gt-sbx, puts the
// cluster-scoped objects in P and the namespaced ones in W by scope, and its id
// differs from the control id for the same files.
func TestClusterShapeSbxPlanRecordsClusterAndPhases(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	objects := sbxPlanObjects(t)
	if err := runTownClusterPlan(context.Background(), sbxPlanDeps(t, objects), sbxPlanKube(t, map[string]string{}), io.Discard, dir, sbxPlanFlags(), atomicfile.WriteJSON); err != nil {
		t.Fatalf("runTownClusterPlan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	if rec.Cluster != clusterSbx {
		t.Fatalf("plan.json cluster = %q, want %q", rec.Cluster, clusterSbx)
	}
	want := map[string]string{}
	static := 0
	for i, object := range objects {
		phase := planPhaseWorkloads
		if object.Cluster {
			phase = planPhaseStatic
			static++
		}
		want[sbxObjectFileName(i, object)] = phase
	}
	if len(rec.Files) != len(objects) {
		t.Fatalf("plan.json lists %d files, want %d", len(rec.Files), len(objects))
	}
	for _, f := range rec.Files {
		if f.Phase != want[f.Name] {
			t.Errorf("%s is in phase %s, want %s by its scope", f.Name, f.Phase, want[f.Name])
		}
	}
	if static != 4 {
		t.Errorf("phase P holds %d objects, want the four PriorityClasses", static)
	}
	listed := planListedFiles(t, dir)
	if full, _ := planIDFor(clusterSbx, listed); rec.ID != full {
		t.Errorf("plan.json id = %s, want %s", rec.ID, full)
	}
	if control, _ := planIDFor(clusterControl, listed); control == rec.ID {
		t.Errorf("the gt-sbx id equals the control id for the same files")
	}
}

// TestClusterShapeSbxPlanReadsThroughPhaseKubeconfig: a cluster-scoped object is
// read under the policy kubeconfig and a namespaced one under the apply kubeconfig.
func TestClusterShapeSbxPlanReadsThroughPhaseKubeconfig(t *testing.T) {
	t.Parallel()
	gets := map[string]string{}
	if err := runTownClusterPlan(context.Background(), sbxPlanDeps(t, sbxPlanObjects(t)), sbxPlanKube(t, gets), io.Discard, t.TempDir(), sbxPlanFlags(), atomicfile.WriteJSON); err != nil {
		t.Fatalf("runTownClusterPlan: %v", err)
	}
	flags := sbxPlanFlags()
	var static, workloads int
	for resource, kubeconfig := range gets {
		want := flags.applyKubeconfig
		if strings.HasPrefix(resource, "priorityclass/") {
			want = flags.policyKubeconfig
			static++
		} else {
			workloads++
		}
		if kubeconfig != want {
			t.Errorf("%s was read under %s, want %s by its scope", resource, kubeconfig, want)
		}
	}
	if static == 0 || workloads == 0 {
		t.Fatalf("read %d cluster-scoped and %d namespaced objects, want both", static, workloads)
	}
}

// TestClusterShapeSbxPlanChange: every sandbox file answers configured and is diffed
// under its own phase's kubeconfig; a diff with no difference records class none and
// prints nothing, and one that changes only the annotation records and prints
// annotation-only.
func TestClusterShapeSbxPlanChange(t *testing.T) {
	t.Parallel()
	diffs := map[string]string{}
	first := ""
	answer := sbxPlanKube(t, map[string]string{})
	kube := func(ctx context.Context, cwd string, env []string, name string, args ...string) (string, int, error) {
		if file, kubeconfig, ok := planDiffOf(name, args); ok {
			base := filepath.Base(file)
			diffs[base] = kubeconfig
			if first == "" {
				first = base
				return planDiffAnnotation, 1, nil
			}
			return "", 0, nil
		}
		return answer(ctx, cwd, env, name, args...)
	}
	dir, out := t.TempDir(), &bytes.Buffer{}
	if err := runTownClusterPlan(context.Background(), sbxPlanDeps(t, sbxPlanObjects(t)), kube, out, dir, sbxPlanFlags(), atomicfile.WriteJSON); err != nil {
		t.Fatalf("runTownClusterPlan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	if len(rec.Files) == 0 || len(diffs) != len(rec.Files) {
		t.Fatalf("the plan ran %d diffs for %d configured files, want one each", len(diffs), len(rec.Files))
	}
	for _, f := range rec.Files {
		want := string(planChangeNone)
		if f.Name == first {
			want = string(planChangeAnnotation)
		}
		if f.Change != want {
			t.Errorf("plan.json change for %s = %q, want %q", f.Name, f.Change, want)
		}
		if printed := strings.Contains(out.String(), "\n"+f.Name+": "+want+"\n"); printed != (want != string(planChangeNone)) {
			t.Errorf("the plan printed %q for %s, want its class line only when the class is not none", out.String(), f.Name)
		}
		kubeconfig := sbxPlanFlags().applyKubeconfig
		if f.Phase == planPhaseStatic {
			kubeconfig = sbxPlanFlags().policyKubeconfig
		}
		if got := diffs[f.Name]; got != kubeconfig {
			t.Errorf("%s's diff ran under %q, want its phase %s kubeconfig %q", f.Name, got, f.Phase, kubeconfig)
		}
	}
}

// TestClusterShapeSbxPlanImageChanges: the gt-sbx plan records image_changes for a
// file whose diff changes its image, trimming and signing the image lines only, and
// none for a file whose diff leaves its image alone.
func TestClusterShapeSbxPlanImageChanges(t *testing.T) {
	t.Parallel()
	const diff = "-        image: registry.example/gt:old\n+        image: registry.example/gt:new\n-          value: secret-old\n+          value: secret-new"
	want := []string{"- image: registry.example/gt:old", "+ image: registry.example/gt:new"}
	target := ""
	answer := sbxPlanKube(t, map[string]string{})
	kube := func(ctx context.Context, cwd string, env []string, name string, args ...string) (string, int, error) {
		if file, _, ok := planDiffOf(name, args); ok && target == "" {
			target = filepath.Base(file)
			return diff, 1, nil
		}
		return answer(ctx, cwd, env, name, args...)
	}
	dir := t.TempDir()
	if err := runTownClusterPlan(context.Background(), sbxPlanDeps(t, sbxPlanObjects(t)), kube, io.Discard, dir, sbxPlanFlags(), atomicfile.WriteJSON); err != nil {
		t.Fatalf("runTownClusterPlan: %v", err)
	}
	rec, body := readPlanRecord(t, dir)
	if target == "" {
		t.Fatal("the plan ran no diff, want one for the configured file")
	}
	for _, f := range rec.Files {
		if f.Name == target {
			if !slices.Equal(f.ImageChanges, want) {
				t.Errorf("%s image_changes = %q, want %q", f.Name, f.ImageChanges, want)
			}
			continue
		}
		if len(f.ImageChanges) != 0 {
			t.Errorf("%s image_changes = %q, want none", f.Name, f.ImageChanges)
		}
	}
	if strings.Contains(string(body), "secret-old") || strings.Contains(string(body), "secret-new") {
		t.Errorf("plan.json kept an env value, want only the image lines: %s", body)
	}
}

// TestClusterShapeSbxPlanResourceChanges: the gt-sbx plan records resource_changes
// for a file whose diff changes a quantity, trimming and signing the quantity lines
// only, and none for a file whose diff leaves its quantities alone.
func TestClusterShapeSbxPlanResourceChanges(t *testing.T) {
	t.Parallel()
	const diff = "-          memory: 512Mi\n+          memory: 1Gi\n-          value: secret-old\n+          value: secret-new"
	want := []string{"- memory: 512Mi", "+ memory: 1Gi"}
	target := ""
	answer := sbxPlanKube(t, map[string]string{})
	kube := func(ctx context.Context, cwd string, env []string, name string, args ...string) (string, int, error) {
		if file, _, ok := planDiffOf(name, args); ok && target == "" {
			target = filepath.Base(file)
			return diff, 1, nil
		}
		return answer(ctx, cwd, env, name, args...)
	}
	dir := t.TempDir()
	if err := runTownClusterPlan(context.Background(), sbxPlanDeps(t, sbxPlanObjects(t)), kube, io.Discard, dir, sbxPlanFlags(), atomicfile.WriteJSON); err != nil {
		t.Fatalf("runTownClusterPlan: %v", err)
	}
	rec, body := readPlanRecord(t, dir)
	if target == "" {
		t.Fatal("the plan ran no diff, want one for the configured file")
	}
	for _, f := range rec.Files {
		if f.Name == target {
			if !slices.Equal(f.ResourceChanges, want) {
				t.Errorf("%s resource_changes = %q, want %q", f.Name, f.ResourceChanges, want)
			}
			continue
		}
		if len(f.ResourceChanges) != 0 {
			t.Errorf("%s resource_changes = %q, want none", f.Name, f.ResourceChanges)
		}
	}
	if strings.Contains(string(body), "secret-old") || strings.Contains(string(body), "secret-new") {
		t.Errorf("plan.json kept an env value, want only the resource lines: %s", body)
	}
}

// TestClusterShapeSbxPlanRefuses: a Secret document, an unknown cluster and the sbx
// inputs given to control each refuse before any plan.json is written.
func TestClusterShapeSbxPlanRefuses(t *testing.T) {
	t.Parallel()
	secret := k8s.StaticObject{Kind: "Secret", Name: "bd-token", Namespace: "gt", Doc: []byte("apiVersion: v1\nkind: Secret\n")}
	for _, tc := range []struct {
		name    string
		objects []k8s.StaticObject
		flags   planFlags
		want    string
	}{
		{"a Secret document", append(sbxPlanObjects(t), secret), sbxPlanFlags(), "Secrets stay operator-created"},
		{"an unknown cluster", sbxPlanObjects(t), planFlags{cluster: "gt-prod"}, "not a cluster the plan knows"},
		{"the sbx manifest for control", sbxPlanObjects(t), planFlags{cluster: clusterControl, sbx: planSbxInputs{manifests: "/manifest"}}, "gt-sbx only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			err := runTownClusterPlan(context.Background(), sbxPlanDeps(t, tc.objects), sbxPlanKube(t, map[string]string{}), io.Discard, dir, tc.flags, atomicfile.WriteJSON)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runTownClusterPlan = %v, want a refusal naming %q", err, tc.want)
			}
			if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !os.IsNotExist(statErr) {
				t.Errorf("plan.json exists after a refusal, want none")
			}
		})
	}
}

// TestClusterShapeSbxPlanRefusesForbiddenSecret: a gt-sbx Deployment mounting a Secret the apply identity may not read refuses it and defers nothing.
func TestClusterShapeSbxPlanRefusesForbiddenSecret(t *testing.T) {
	t.Parallel()
	kube := func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if _, _, _, ok := planSecretGetOf(name, args); ok {
			return "Error from server (Forbidden): secrets is forbidden", 1, nil
		}
		return sbxPlanKube(t, map[string]string{})(ctx, dir, env, name, args...)
	}
	dir := t.TempDir()
	err := runTownClusterPlan(context.Background(), sbxPlanDeps(t, append(sbxPlanObjects(t), k8s.StaticObject{Kind: "Deployment", Name: "mounts", Namespace: "gt", Doc: []byte("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: mounts\n  namespace: gt\nspec:\n  template:\n    spec:\n      volumes:\n      - name: bd\n        secret:\n          secretName: bd-token\n")})), kube, io.Discard, dir, sbxPlanFlags(), atomicfile.WriteJSON)
	_, statErr := os.Stat(filepath.Join(dir, planFileName))
	if err == nil || !strings.Contains(err.Error(), "bd-token") || !strings.Contains(err.Error(), "checking the Secrets") || !os.IsNotExist(statErr) {
		t.Fatalf("runTownClusterPlan = %v, want a refusal naming bd-token and no plan.json", err)
	}
}

// TestClusterShapeSbxPlanRunnerRead: the sandbox fake answers a forgejo runner read as unchanged and fails a runner name in another namespace.
func TestClusterShapeSbxPlanRunnerRead(t *testing.T) {
	t.Parallel()
	planFakeRunnerRead(t, func(rec planFailer) update.RunFunc { return sbxPlanKube(rec, map[string]string{}) })
}

// TestClusterShapePlanIDCoversTheCluster: the control id is planID's; any other
// cluster's id differs for the same files and is stable.
func TestClusterShapePlanIDCoversTheCluster(t *testing.T) {
	t.Parallel()
	files := []planFile{{Name: "01-namespace-gt.yaml", Data: []byte("kind: Namespace\n")}}
	control, _ := planID(files)
	if got, _ := planIDFor("", files); got != control {
		t.Errorf("planIDFor(empty) = %s, want the control id %s", got, control)
	}
	if got, _ := planIDFor(clusterControl, files); got != control {
		t.Errorf("planIDFor(control) = %s, want the control id %s", got, control)
	}
	sbxID, _ := planIDFor(clusterSbx, files)
	if sbxID == control {
		t.Errorf("planIDFor(gt-sbx) equals the control id for the same files")
	}
	if again, _ := planIDFor(clusterSbx, files); again != sbxID {
		t.Errorf("planIDFor(gt-sbx) is not stable: %s then %s", sbxID, again)
	}
}
