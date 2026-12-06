package k8spolicy

import (
	"strings"
	"testing"
)

// TestNoBeadAccessKindPolicyHasNoDoltRoute pins the rendered sandbox policy: no
// network policy routes port 3307 (gt-cgtvb8). TestCheckedInKindPolicyIsTheRender
// proves this file is the render of deploy/polecat/policy.yaml.
func TestNoBeadAccessKindPolicyHasNoDoltRoute(t *testing.T) {
	t.Parallel()
	kind := readRepoFile(t, "../../deploy/k8s/policy/kind.yaml")
	if strings.Contains(kind, "port: 3307") {
		t.Errorf("the rendered sandbox policy still routes port 3307:\n%s", kind)
	}
}

// TestNoBeadAccessSandboxServicesHaveNoDolt pins the rendered control-plane
// Service set: no environment names a dolt Service (gt-cgtvb8).
func TestNoBeadAccessSandboxServicesHaveNoDolt(t *testing.T) {
	t.Parallel()
	for _, envName := range []string{"kind", "cloud"} {
		got, err := RenderServices(envName, []byte("control_plane_host: cp.example\n"))
		if err != nil {
			t.Fatalf("RenderServices(%q): %v", envName, err)
		}
		if strings.Contains(got, "{name: dolt,") {
			t.Errorf("%s names a dolt Service:\n%s", envName, got)
		}
	}
}
