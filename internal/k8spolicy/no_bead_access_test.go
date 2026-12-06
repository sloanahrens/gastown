package k8spolicy

import "testing"

// TestNoBeadAccessSandboxServicesHaveNoDolt renders the control-plane Services
// of each environment and judges the documents by name, not by one text layout:
// no environment names a dolt Service (gt-cgtvb8).
func TestNoBeadAccessSandboxServicesHaveNoDolt(t *testing.T) {
	t.Parallel()
	for _, envName := range []string{"kind", "cloud"} {
		got, err := RenderServices(envName, []byte("control_plane_host: host.lima.internal\n"))
		if err != nil {
			t.Fatalf("RenderServices(%q): %v", envName, err)
		}
		if problems := servicesProblems(got); len(problems) != 0 {
			t.Errorf("RenderServices(%q) is not the three reviewed Services: %v", envName, problems)
		}
	}
}
