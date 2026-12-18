package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/update"
)

// planCronJobLiveImage is the daemon digest the cluster runs in trackerbackup-copy.
var planCronJobLiveImage = "registry.example.test/gastown/daemon@sha256:" + strings.Repeat("2", 64)

// planCronJobIn decodes the CronJob the plan rendered into dir and returns it with
// its trackerbackup-copy init container.
func planCronJobIn(t *testing.T, dir string) (map[string]any, map[string]any) {
	t.Helper()
	for _, f := range planWrittenFiles(t, dir) {
		if planFileKind(t, f) != "CronJob" {
			continue
		}
		var doc map[string]any
		if err := yaml.Unmarshal(f.Data, &doc); err != nil {
			t.Fatalf("decoding the planned CronJob %s: %v", f.Name, err)
		}
		pod, _ := planPodObject(doc, "CronJob")
		spec, _, _ := planNestedObject(pod, "spec", "template", "spec")
		entries, _ := spec["initContainers"].([]any)
		for _, raw := range entries {
			if entry, _ := raw.(map[string]any); entry["name"] == k8sdaemon.TrackerBackupCopyContainer {
				return doc, entry
			}
		}
		t.Fatalf("the planned CronJob has no %s init container", k8sdaemon.TrackerBackupCopyContainer)
	}
	t.Fatal("the plan rendered no CronJob")
	return nil, nil
}

// planKubectlCronJob is the plan's cluster read with the tracker-backup CronJob
// answered as the cluster holds it: the planned CronJob with image as its
// trackerbackup-copy image, or, when getErr is set, a failed get. Every other read
// is planKubectlRendered's, which answers the forgejo runner objects; a runner name in another namespace fails report.
func planKubectlCronJob(t *testing.T, report planFailer, dir, image string, getErr error) update.RunFunc {
	t.Helper()
	base := planKubectlRendered(t, dir, planStaticLive(t), nil)
	return func(ctx context.Context, cwd string, env []string, name string, args ...string) (string, int, error) {
		if resource, namespace, ok := planGetOf(name, args); ok {
			if _, elsewhere := planRunnerLive(report, resource, planRunnerNamespace); elsewhere && namespace != planRunnerNamespace {
				report.Fatalf("the plan read %s in namespace %q, which is no forgejo runner object", resource, namespace)
				return "", 0, nil
			}
		}
		if name != "kubectl" || !slices.Contains(args, "cronjob/tracker-backup") {
			return base(ctx, cwd, env, name, args...)
		}
		if getErr != nil {
			return "", 0, getErr
		}
		doc, container := planCronJobIn(t, dir)
		container["image"] = image
		body, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("encoding the live CronJob: %v", err)
		}
		return string(body), 0, nil
	}
}

// TestClusterShapePlanKeepsCronJobImage: the plan keeps the cluster's image of the
// tracker-backup CronJob's trackerbackup-copy container with a kept line, and a
// failed CronJob get ends the plan with no plan.json.
func TestClusterShapePlanKeepsCronJobImage(t *testing.T) {
	t.Parallel()
	errRead := errors.New("the CronJob get was refused")
	for _, tc := range []struct {
		name  string
		image string // the cluster's trackerbackup-copy image
		read  error  // the CronJob get's error; nil answers the get
	}{
		{name: "keeps the cluster image", image: planCronJobLiveImage},
		{name: "a failed read ends the plan", read: errRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, out := planOut(t), &bytes.Buffer{}
			kube := planKubectlCronJob(t, t, dir, tc.image, tc.read)
			err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTownWithByHandPods(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if tc.read != nil {
				if err == nil || !errors.Is(err, tc.read) || !strings.HasPrefix(err.Error(), "gt town cluster plan:") {
					t.Fatalf("running the plan = %v, want an error starting %q that wraps the CronJob get", err, "gt town cluster plan:")
				}
				if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !os.IsNotExist(statErr) {
					t.Fatalf("%s exists after the CronJob get failed: %v", planFileName, statErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("running the plan: %v", err)
			}
			doc, container := planCronJobIn(t, dir)
			if got, _ := container["image"].(string); got != tc.image {
				t.Fatalf("the planned CronJob runs %q in %s, want the cluster's %q", got, k8sdaemon.TrackerBackupCopyContainer, tc.image)
			}
			metadata, _ := doc["metadata"].(map[string]any)
			namespace, _ := metadata["namespace"].(string)
			line := fmt.Sprintf(planKeptImageFormat, "CronJob", namespace, "tracker-backup", "initContainers/"+k8sdaemon.TrackerBackupCopyContainer, tc.image)
			if !slices.Contains(strings.Split(out.String(), "\n"), line) {
				t.Fatalf("the plan's output has no kept line %q:\n%s", line, out.String())
			}
		})
	}
}

// TestClusterShapePlanCronJobRunnerRead: the CronJob fake answers each forgejo runner object as unchanged and fails a runner name in another namespace.
func TestClusterShapePlanCronJobRunnerRead(t *testing.T) {
	t.Parallel()
	planFakeRunnerRead(t, func(rec planFailer) update.RunFunc {
		return planKubectlCronJob(t, rec, t.TempDir(), planCronJobLiveImage, nil)
	})
	rec := &planFatalRecorder{}
	kube := planKubectlCronJob(t, rec, t.TempDir(), planCronJobLiveImage, nil)
	for _, resource := range []string{"deployment/forgejo-runner", "deployment/forgejo-runner-aux", "configmap/forgejo-runner-config", "configmap/forgejo-runner-aux-config", "persistentvolumeclaim/forgejo-runner-dind", "persistentvolumeclaim/forgejo-runner-data", "persistentvolumeclaim/forgejo-runner-aux-dind", "persistentvolumeclaim/forgejo-runner-aux-data"} {
		out, _, _ := kube(context.Background(), "", nil, "kubectl", "--kubeconfig", "/apply", "get", resource, "-n", planRunnerNamespace, "--ignore-not-found", "-o", "json")
		if want, _ := planRunnerLive(t, resource, planRunnerNamespace); rec.msg != "" || out != want {
			t.Fatalf("%s: refused %q or answered %q, want the unchanged answer", resource, rec.msg, out)
		}
	}
}
