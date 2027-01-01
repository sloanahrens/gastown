package cmd

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	updatejob "github.com/steveyegge/gastown/deploy/k8s/update-job"
	"github.com/steveyegge/gastown/internal/atomicfile"
)

// planImageDoc is a Deployment running image as container gt, carrying polecat
// as gastown.dev/polecat-image only when it is not empty.
func planImageDoc(polecat, image string) map[string]any {
	template := map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "gt", "image": image}}}}
	if polecat != "" {
		template["metadata"] = map[string]any{"annotations": map[string]any{k8sdaemon.PolecatImageAnnotation: polecat}}
	}
	return map[string]any{"kind": "Deployment", "spec": map[string]any{"template": template}}
}

// TestClusterShapePlanImageRollDiffers drives planImageRollDiffers over the two
// differences the drift compare skips; a missing live container is its own.
func TestClusterShapePlanImageRollDiffers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		rendered, live map[string]any
		want           bool
	}{
		{"a differing container image", planImageDoc("", "gt:rendered"), planImageDoc("", "gt:live"), true},
		{"a differing polecat-image annotation", planImageDoc("polecat:rendered", "gt:same"), planImageDoc("polecat:live", "gt:same"), true},
		{"neither differs", planImageDoc("polecat:same", "gt:same"), planImageDoc("polecat:same", "gt:same"), false},
		{"the live object lacks the container", planImageDoc("", "gt:rendered"), map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{}}}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			differs, err := planImageRollDiffers(tc.rendered, tc.live)
			if err != nil || differs != tc.want {
				t.Fatalf("planImageRollDiffers() = %t, %v, want %t and no error", differs, err, tc.want)
			}
		})
	}
}

// TestClusterShapePlanImageRollShape drives planImageRollDiffers over a document
// whose shape hides an image: an error naming the key path, never a false.
func TestClusterShapePlanImageRollShape(t *testing.T) {
	t.Parallel()
	const image = "registry.example/gt:roll"
	good := planImageDoc("", image)
	podSpec := func(containers any) map[string]any {
		return map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": containers}}}}
	}
	annotations := func(value any) map[string]any {
		doc := planImageDoc("", image)
		doc["spec"].(map[string]any)["template"].(map[string]any)["metadata"] = map[string]any{"annotations": value}
		return doc
	}
	badAnnotation := map[string]any{k8sdaemon.PolecatImageAnnotation: 7}
	cases := []struct {
		name           string
		rendered, live map[string]any
	}{
		{"the pod template spec is absent", map[string]any{"spec": map[string]any{"template": map[string]any{}}}, good},
		{"the containers are not a list", podSpec("gt"), good},
		{"a container entry is not an object", podSpec([]any{"gt"}), good},
		{"a container names no container", podSpec([]any{map[string]any{"image": image}}), good},
		{"a container names no image", podSpec([]any{map[string]any{"name": "gt"}}), good},
		{"the annotations are not an object", annotations("gt"), good},
		{"the polecat-image annotation is not a string", annotations(badAnnotation), good},
		{"the live polecat-image annotation is not a string", good, annotations(badAnnotation)},
		{"the live object's shape is unreadable", good, map[string]any{"spec": image}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			differs, err := planImageRollDiffers(tc.rendered, tc.live)
			if err == nil || differs {
				t.Fatalf("planImageRollDiffers() = %t, %v, want false and an error for an unreadable document", differs, err)
			}
			if strings.Contains(err.Error(), "registry.example") {
				t.Fatalf("planImageRollDiffers() error = %q, want the key path only and no document value", err)
			}
		})
	}
}

// TestClusterShapePlanImageRollRefusal drives planImageRollRefusal: it names the
// update Job as the way to roll an image and carries no image digest.
func TestClusterShapePlanImageRollRefusal(t *testing.T) {
	t.Parallel()
	err := planImageRollRefusal()
	if err == nil {
		t.Fatal("planImageRollRefusal() = nil, want the refusal")
	}
	message := err.Error()
	for _, want := range []string{updatejob.Name + " Job", "Role " + updateRoleName} {
		if !strings.Contains(message, want) {
			t.Fatalf("planImageRollRefusal() = %q, want it to name %q", message, want)
		}
	}
	if regexp.MustCompile(`\b[0-9a-f]{64}\b`).MatchString(message) || strings.Contains(message, "sha256:") {
		t.Fatalf("planImageRollRefusal() = %q, want no image digest", message)
	}
}

// TestClusterShapePlanImageChangesRecorded: a planned Deployment's image diff
// records image_changes signed - and +; beside an env change only the image lines
// are recorded; and a diff with no image change writes no image_changes key.
func TestClusterShapePlanImageChangesRecorded(t *testing.T) {
	t.Parallel()
	imageDiff := "-        image: registry.example/gt:old\n+        image: registry.example/gt:new"
	envDiff := "-          value: old-secret-value\n+          value: new-secret-value"
	wantImages := []string{"- image: registry.example/gt:old", "+ image: registry.example/gt:new"}
	for _, tc := range []struct {
		name, diff string
		want       []string
	}{
		{"an image change", "--- a/dashboard.yaml\n+++ b/dashboard.yaml\n@@ -1,2 +1,2 @@\n" + imageDiff, wantImages},
		{"an image change beside an env change", imageDiff + "\n" + envDiff, wantImages},
		{"no image change", envDiff, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, out := planOut(t), &bytes.Buffer{}
			base := planKubectlRendered(t, dir, planStaticLive(t), nil)
			target := ""
			kube := func(ctx context.Context, workdir string, env []string, name string, args ...string) (string, int, error) {
				if file, _, ok := planDiffOf(name, args); ok {
					body, err := os.ReadFile(file)
					if err != nil {
						t.Fatalf("reading the diffed file %s: %v", file, err)
					}
					if planWantDeployment(t, planFile{Name: filepath.Base(file), Data: body}) == "deployment/"+k8sdaemon.DashboardName {
						target = filepath.Base(file)
						return tc.diff, 1, nil
					}
					return "", 0, nil
				}
				return base(ctx, workdir, env, name, args...)
			}
			if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTownWithDashboardImage(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
				t.Fatalf("runTownClusterPlan: %v", err)
			}
			rec, body := readPlanRecord(t, dir)
			i := slices.IndexFunc(rec.Files, func(rf planRecordFile) bool { return rf.Name == target })
			if i < 0 || !slices.Equal(rec.Files[i].ImageChanges, tc.want) || strings.Contains(string(body), "secret-value") ||
				strings.Contains(string(body), `"image_changes"`) != (tc.want != nil) {
				t.Fatalf("image_changes for %s, want %q; plan.json = %s", target, tc.want, body)
			}
		})
	}
}

// TestClusterShapePlanResourceChangesRecorded: a planned Deployment's resource
// diff records resource_changes signed - and +; beside an env change only the
// resource lines are recorded; and a diff with no quantity change writes no
// resource_changes key.
func TestClusterShapePlanResourceChangesRecorded(t *testing.T) {
	t.Parallel()
	memoryDiff := "-          memory: 512Mi\n+          memory: 1Gi"
	envDiff := "-          value: old-secret-value\n+          value: new-secret-value"
	wantResources := []string{"- memory: 512Mi", "+ memory: 1Gi"}
	for _, tc := range []struct {
		name, diff string
		want       []string
	}{
		{"a memory limit change", "--- a/dashboard.yaml\n+++ b/dashboard.yaml\n@@ -1,2 +1,2 @@\n" + memoryDiff, wantResources},
		{"a memory change beside an env change", memoryDiff + "\n" + envDiff, wantResources},
		{"no quantity change", envDiff, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, out := planOut(t), &bytes.Buffer{}
			base := planKubectlRendered(t, dir, planStaticLive(t), nil)
			target := ""
			kube := func(ctx context.Context, workdir string, env []string, name string, args ...string) (string, int, error) {
				if file, _, ok := planDiffOf(name, args); ok {
					body, err := os.ReadFile(file)
					if err != nil {
						t.Fatalf("reading the diffed file %s: %v", file, err)
					}
					if planWantDeployment(t, planFile{Name: filepath.Base(file), Data: body}) == "deployment/"+k8sdaemon.DashboardName {
						target = filepath.Base(file)
						return tc.diff, 1, nil
					}
					return "", 0, nil
				}
				return base(ctx, workdir, env, name, args...)
			}
			if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTownWithDashboardImage(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
				t.Fatalf("runTownClusterPlan: %v", err)
			}
			rec, body := readPlanRecord(t, dir)
			i := slices.IndexFunc(rec.Files, func(rf planRecordFile) bool { return rf.Name == target })
			if i < 0 || !slices.Equal(rec.Files[i].ResourceChanges, tc.want) || strings.Contains(string(body), "secret-value") ||
				strings.Contains(string(body), `"resource_changes"`) != (tc.want != nil) {
				t.Fatalf("resource_changes for %s, want %q; plan.json = %s", target, tc.want, body)
			}
		})
	}
}

// TestClusterShapePlanImageChangesUnread: a file whose diff is not read records no
// image_changes: one whose dry run reports it created, and one whose dry run is
// deferred to phase P.
func TestClusterShapePlanImageChangesUnread(t *testing.T) {
	t.Parallel()
	t.Run("a created file records none", func(t *testing.T) {
		t.Parallel()
		base := planKubectl(t)
		created := 0
		kube := func(ctx context.Context, workdir string, env []string, name string, args ...string) (string, int, error) {
			if file, _, ok := planDryRunOf(name, args); ok {
				if planDaemonFile(t, file) {
					return "deployment.apps/daemon unchanged (server dry run)", 0, nil
				}
				created++
				return "deployment.apps/x created (server dry run)", 0, nil
			}
			if _, _, ok := planDiffOf(name, args); ok {
				t.Fatal("a created file was diffed, want no diff read")
			}
			return base(ctx, workdir, env, name, args...)
		}
		dir := planOut(t)
		if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, io.Discard, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
			t.Fatalf("runTownClusterPlan: %v", err)
		}
		rec, body := readPlanRecord(t, dir)
		if created == 0 {
			t.Fatal("the plan sent no created dry run, so the created row proves nothing")
		}
		for _, f := range rec.Files {
			if len(f.ImageChanges) != 0 {
				t.Errorf("%s image_changes = %q, want none for a created file", f.Name, f.ImageChanges)
			}
		}
		if strings.Contains(string(body), `"image_changes"`) {
			t.Errorf("plan.json = %s, want no image_changes key for created files", body)
		}
	})
	t.Run("a deferred dry run records none", func(t *testing.T) {
		t.Parallel()
		file := planDeferrableFile(t)
		dir := planOut(t)
		kube := planDeferringKube(planKubectlRendered(t, dir, planStaticLiveOneDrifted(t), nil), file, nil)
		if err := runTownClusterPlan(t.Context(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, io.Discard, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
			t.Fatalf("running the plan: %v", err)
		}
		rec, body := readPlanRecord(t, dir)
		deferred := false
		for _, f := range rec.Files {
			if f.Name == file {
				deferred = f.DryRunDeferred
			}
			if len(f.ImageChanges) != 0 {
				t.Errorf("%s image_changes = %q, want none", f.Name, f.ImageChanges)
			}
		}
		if !deferred {
			t.Fatalf("plan.json does not mark %s deferred, so the deferred row did not run", file)
		}
		if strings.Contains(string(body), `"image_changes"`) {
			t.Errorf("plan.json = %s, want no image_changes key", body)
		}
	})
}
