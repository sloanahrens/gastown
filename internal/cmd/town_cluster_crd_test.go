package cmd

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/deploy/k8s"
	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/update"
)

// sandboxCRD is the agent-sandbox CRD the set holds: a spec and a status, no server default.
const sandboxCRD = "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata: {name: sandboxes.agents.x-k8s.io}\nspec: {group: agents.x-k8s.io, names: {kind: Sandbox, plural: sandboxes}, scope: Namespaced, versions: [{name: v1alpha1, served: true}]}\nstatus: {storedVersions: []}\n"

// TestClusterCRDPlan: a gt-sbx set holding the CRD writes plan.json with it in phase P.
func TestClusterCRDPlan(t *testing.T) {
	t.Parallel()
	crd := k8s.StaticObject{Kind: "CustomResourceDefinition", Name: "sandboxes.agents.x-k8s.io", Cluster: true, Doc: []byte(sandboxCRD)}
	objects := append(sbxPlanObjects(t), crd)
	dir := t.TempDir()
	if err := runTownClusterPlan(context.Background(), sbxPlanDeps(t, objects), sbxPlanKube(t, map[string]string{}), io.Discard, dir, sbxPlanFlags(), atomicfile.WriteJSON); err != nil {
		t.Fatalf("runTownClusterPlan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	want := sbxObjectFileName(len(objects)-1, crd)
	if !slices.ContainsFunc(rec.Files, func(f planRecordFile) bool { return f.Name == want && f.Phase == planPhaseStatic }) {
		t.Fatalf("plan.json does not list %s in phase %s", want, planPhaseStatic)
	}
}

// TestClusterCRDCompareRunnerRead: the CRD compare's absent-CRD fake and the sandbox plan fake answer a forgejo runner read as unchanged and fail a runner name in another namespace.
func TestClusterCRDCompareRunnerRead(t *testing.T) {
	t.Parallel()
	planFakeRunnerRead(t, func(rec planFailer) update.RunFunc { return planCRDAbsentKube(rec) })
	planFakeRunnerRead(t, func(rec planFailer) update.RunFunc { return sbxPlanKube(rec, map[string]string{}) })
}

// planCRDAbsentKube is the CRD compare's fake for an absent CRD: a forgejo runner read answers planRunnerGet, any other get absent.
func planCRDAbsentKube(t planFailer) update.RunFunc {
	return func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
		if live, ok := planRunnerGet(t, name, args); ok {
			return live, 0, nil
		}
		return "", 0, nil
	}
}

func crdSeams(t *testing.T, mutate func(live map[string]any)) (driftTarget, clusterDriftDeps) {
	crd := k8s.StaticObject{Kind: "CustomResourceDefinition", Name: "sandboxes.agents.x-k8s.io", Cluster: true, Doc: []byte(sandboxCRD)}
	targets, _, err := staticObjectTargets([]k8s.StaticObject{crd}, policyTargetsCovered)
	if err != nil {
		t.Fatalf("staticObjectTargets: %v", err)
	}
	d, _, _ := driftTestSeams(t, nil)
	d.kubectl, _ = driftStaticReader(t, targets, func(_ *testing.T, _ driftTarget, live map[string]any) { mutate(live) })
	return driftStaticTarget(t, targets, "customresourcedefinition/sandboxes.agents.x-k8s.io"), d
}

// TestClusterCRDCompare: defaults and status are no difference, a changed served flag is one, an absent CRD is absent.
func TestClusterCRDCompare(t *testing.T) {
	t.Parallel()
	target, d := crdSeams(t, func(live map[string]any) {
		driftObjectAt(live, "spec")["conversion"] = map[string]any{"strategy": "None"}
		driftObjectAt(driftObjectAt(live, "spec"), "names")["listKind"] = "SandboxList"
		live["status"] = map[string]any{"storedVersions": []any{"v1alpha1", "v1beta1"}}
	})
	if lines, absent, err := target.differencesAndAbsence(context.Background(), d); err != nil || absent || len(lines) != 0 {
		t.Errorf("defaults and status printed %q (absent %v, err %v), want no difference line", lines, absent, err)
	}
	target, d = crdSeams(t, func(live map[string]any) {
		driftObjectAt(live, "spec")["versions"].([]any)[0].(map[string]any)["served"] = false
	})
	if lines, _, err := target.differencesAndAbsence(context.Background(), d); err != nil || len(lines) != 1 || !strings.HasPrefix(lines[0], "spec.versions[0].served: rendered ") {
		t.Errorf("a changed served flag printed %q (err %v), want one line at spec.versions[0].served", lines, err)
	}
	target, d = crdSeams(t, func(map[string]any) {})
	d.kubectl = planCRDAbsentKube(t)
	if lines, absent, err := target.differencesAndAbsence(context.Background(), d); err != nil || !absent || len(lines) == 0 {
		t.Errorf("an absent CRD printed %q (absent %v, err %v), want it reported absent", lines, absent, err)
	}
}

// TestClusterCRDRefusesNoSpec: a CRD document with no spec mapping is refused, naming the CRD.
func TestClusterCRDRefusesNoSpec(t *testing.T) {
	t.Parallel()
	crd := k8s.StaticObject{Kind: "CustomResourceDefinition", Name: "sandboxes.agents.x-k8s.io", Cluster: true, Doc: []byte("apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata: {name: sandboxes.agents.x-k8s.io}\n")}
	_, _, err := staticObjectTargets([]k8s.StaticObject{crd}, policyTargetsCovered)
	if err == nil || !strings.Contains(err.Error(), "sandboxes.agents.x-k8s.io") || !strings.Contains(err.Error(), "has no spec mapping") {
		t.Fatalf("staticObjectTargets = %v, want a refusal naming the CRD and its missing spec", err)
	}
}
