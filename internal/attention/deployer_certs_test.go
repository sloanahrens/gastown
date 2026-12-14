package attention

import "testing"

// TestHostDeployerCertKindIsRegistered pins the deployer certificate kind's
// listing, rule, flags and owner (gt-icxlvd).
func TestHostDeployerCertKindIsRegistered(t *testing.T) {
	t.Parallel()

	listed := false
	for _, k := range Kinds() {
		listed = listed || k == KindHostDeployerCert
	}
	if !listed {
		t.Errorf("Kinds() does not list %q", KindHostDeployerCert)
	}
	if got := RuleFor(Item{Kind: KindHostDeployerCert}); got != RuleHostDeployerCert {
		t.Errorf("RuleFor(%q) = %q, want %q", KindHostDeployerCert, got, RuleHostDeployerCert)
	}
	if got := RuleHostDeployerCert; got != "host.deployer_cert_expiring" {
		t.Errorf("RuleHostDeployerCert = %q, want %q", got, "host.deployer_cert_expiring")
	}
	if f, ok := Flags(RuleHostDeployerCert); !ok || f != flagsAsk {
		t.Errorf("Flags(%q) = %+v (found %v), want flagsAsk", RuleHostDeployerCert, f, ok)
	}
	if got := RuleOwner(RuleHostDeployerCert); got != OwnerOverseer {
		t.Errorf("RuleOwner(%q) = %q, want %q", RuleHostDeployerCert, got, OwnerOverseer)
	}
}
