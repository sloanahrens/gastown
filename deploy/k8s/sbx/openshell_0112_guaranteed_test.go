package sbx

import (
	"context"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// renderOpenShell0112 renders the 0.1.12 fixture and returns it beside the chart.
func renderOpenShell0112(t *testing.T) (Chart, []byte) {
	t.Helper()
	raw, err := os.ReadFile(openshell0112FixturePath)
	if err != nil {
		t.Fatalf("reading %s: %v", openshell0112FixturePath, err)
	}
	var calls []runnerCall
	chart, err := OpenShell(context.Background(), outputRunner(&calls, raw, nil), "chart", "values.yaml")
	if err != nil {
		t.Fatalf("OpenShell(0.1.12 fixture): %v", err)
	}
	return chart, raw
}

// TestOpenShell0112Secrets holds the 0.1.4 Secret names, in order, though the
// certgen Job also takes --server-san arguments.
func TestOpenShell0112Secrets(t *testing.T) {
	t.Parallel()
	chart, raw := renderOpenShell0112(t)
	if n := strings.Count(string(raw), "--server-san="); n != 3 {
		t.Fatalf("the fixture passes %d --server-san= arguments, want 3", n)
	}
	wantSecrets := []string{"openshell-credential-storage-key-encryption-key", "openshell-server-tls",
		"openshell-client-tls", "openshell-jwt-keys"}
	if !slices.Equal(chart.Secrets, wantSecrets) {
		t.Errorf("Secrets = %q, want %q", chart.Secrets, wantSecrets)
	}
	for _, object := range chart.Objects {
		if object.Kind == "Secret" {
			t.Errorf("Objects holds the Secret %s", object.Name)
		}
	}
}

// TestOpenShell0112Guaranteed sizes openshell-gateway Guaranteed, replacing the fixture's 100m request.
func TestOpenShell0112Guaranteed(t *testing.T) {
	t.Parallel()
	chart, _ := renderOpenShell0112(t)
	object, ok := findStatic(chart.Objects, "StatefulSet", "openshell")
	if !ok {
		t.Fatalf("Objects = %+v, want the StatefulSet openshell", chart.Objects)
	}
	var gateway statefulSetDoc
	if err := yaml.Unmarshal(object.Doc, &gateway); err != nil {
		t.Fatalf("parsing the sized StatefulSet: %v", err)
	}
	containers := gateway.Spec.Template.Spec.Containers
	if len(containers) != 1 || containers[0].Name != "openshell-gateway" {
		t.Fatalf("containers = %+v, want the one container openshell-gateway", containers)
	}
	want := map[string]string{"cpu": "500m", "memory": "1Gi"}
	requests, limits := containers[0].Resources.Requests, containers[0].Resources.Limits
	if !maps.Equal(requests, want) || !maps.Equal(limits, want) {
		t.Errorf("requests = %v, limits = %v, want both %v", requests, limits, want)
	}
}
