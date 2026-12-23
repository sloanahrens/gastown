package daemon

import "testing"

// TestBdGatewayCredentialCopiesAreMemoryBacked holds each gateway credential copy to an
// emptyDir with the Memory medium, so the copy lives in tmpfs and not on the node's disk.
// The daemon's temp volume is not a credential, so it keeps an empty medium.
func TestBdGatewayCredentialCopiesAreMemoryBacked(t *testing.T) {
	t.Parallel()
	v := bdGatewayTrackerTokenValues(t)
	v.BdGatewayDoltCredentialSecret = testBdGatewayDoltCredentialSecret
	v.BdGatewayDoltSQLCredentialSecret = testBdGatewayDoltSQLCredentialSecret
	m := mustBuild(t, v)
	pod := m.BdGatewayDeployment.Spec.Template.Spec
	for _, name := range []string{
		bdGatewayTokensVolume,
		bdGatewayDoltCredentialVolume,
		bdGatewayDoltSQLCredentialVolume,
		bdGatewayTrackerTokenVolume,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			vol := renderVolume(pod, name)
			if vol == nil || vol.EmptyDir == nil {
				t.Fatalf("the gateway pod has no emptyDir volume %q", name)
			}
			if vol.EmptyDir.Medium != "Memory" {
				t.Errorf("the gateway volume %q has medium %q, want %q", name, vol.EmptyDir.Medium, "Memory")
			}
		})
	}
	t.Run("the daemon temp volume keeps an empty medium", func(t *testing.T) {
		t.Parallel()
		vol := renderVolume(m.Deployment.Spec.Template.Spec, TempVolume)
		if vol == nil || vol.EmptyDir == nil {
			t.Fatalf("the daemon pod has no emptyDir volume %q", TempVolume)
		}
		if vol.EmptyDir.Medium != "" {
			t.Errorf("the daemon volume %q has medium %q, want an empty medium (the node's disk)", TempVolume, vol.EmptyDir.Medium)
		}
	})
}
