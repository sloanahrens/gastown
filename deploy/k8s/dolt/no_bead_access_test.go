package dolt

import "testing"

// TestNoBeadAccessDaemonDoltServiceStays pins the daemon's Dolt Service: the
// sandbox route is gone (gt-cgtvb8), but the Service the daemon's Dolt pod
// answers on still publishes 3307.
func TestNoBeadAccessDaemonDoltServiceStays(t *testing.T) {
	t.Parallel()
	m, err := Build(goldenConfig())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if ports := m.Service.Spec.Ports; len(ports) != 1 || ports[0].Port != 3307 {
		t.Fatalf("the daemon's Dolt Service publishes %+v, want one port on 3307", ports)
	}
}
