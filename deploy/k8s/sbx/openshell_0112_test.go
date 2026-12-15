package sbx

import (
	"context"
	"os"
	"slices"
	"testing"
)

const openshell0112FixturePath = "testdata/openshell-0.1.12-trimmed.yaml"

// TestOpenShell0112Objects holds the render to chart 0.1.12's output: the
// ConfigMap, peer Service, peer Role and peer RoleBinding that 0.1.4 did not
// render are kept with the gateway StatefulSet, each in the release namespace
// and not hooked, and the certgen hook Job is the only document dropped.
func TestOpenShell0112Objects(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(openshell0112FixturePath)
	if err != nil {
		t.Fatalf("reading %s: %v", openshell0112FixturePath, err)
	}
	var calls []runnerCall
	chart, err := OpenShell(context.Background(), outputRunner(&calls, raw, nil), "chart", "values.yaml")
	if err != nil {
		t.Fatalf("OpenShell(0.1.12 fixture): %v", err)
	}

	wantObjects := []string{
		"ConfigMap/openshell-config",
		"Service/openshell-peer",
		"Role/openshell-peer",
		"RoleBinding/openshell-peer",
		"StatefulSet/openshell",
	}
	gotObjects := make([]string, 0, len(chart.Objects))
	for _, object := range chart.Objects {
		gotObjects = append(gotObjects, object.Kind+"/"+object.Name)
		if object.Namespace != openshellName || object.Cluster {
			t.Errorf("%s %s = namespace %q cluster %v, want namespace %q and not cluster-scoped",
				object.Kind, object.Name, object.Namespace, object.Cluster, openshellName)
		}
		if hasHookNode(object.Doc) {
			t.Errorf("%s %s in Objects carries the hook annotation", object.Kind, object.Name)
		}
	}
	if !slices.Equal(gotObjects, wantObjects) {
		t.Errorf("Objects = %q, want %q", gotObjects, wantObjects)
	}

	wantHooks := []string{"Job/openshell-certgen"}
	if !slices.Equal(chart.Hooks, wantHooks) {
		t.Errorf("Hooks = %q, want %q", chart.Hooks, wantHooks)
	}
}
