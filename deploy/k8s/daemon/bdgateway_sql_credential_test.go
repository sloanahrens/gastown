package daemon

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testBdGatewayDoltSQLCredentialSecret is the sql credential Secret name the tests render.
const testBdGatewayDoltSQLCredentialSecret = "bd-gateway-dolt-sql-credentials"

// bdGatewayDoltSQLCredentialValues is bdGatewayWorkloadValues with the sql credential
// Secret named.
func bdGatewayDoltSQLCredentialValues(t *testing.T) Values {
	t.Helper()
	v := bdGatewayWorkloadValues(t)
	v.BdGatewayDoltSQLCredentialSecret = testBdGatewayDoltSQLCredentialSecret
	return v
}

// TestBdGatewayDoltSQLCredentialRefusals drives the four refusals: a name the API server
// would not accept, a rehearsal render, which mounts no live-pod credential, a render with
// no gateway image, and the requirement with no name. Each names its field, and a refused
// Build returns no gateway.
func TestBdGatewayDoltSQLCredentialRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		field  string
		mutate func(*Values)
	}{
		{"a name that is not a DNS-1123 subdomain", "Values.BdGatewayDoltSQLCredentialSecret", func(v *Values) { v.BdGatewayDoltSQLCredentialSecret = "Dolt_SQL_Credentials" }},
		{"a rehearsal render", "Values.BdGatewayDoltSQLCredentialSecret", func(v *Values) {
			v.Rehearsal = true
			v.Namespace = "gt-rehearsal"
			v.ConfirmContainerStopped = false
			v.OMToken = false
		}},
		{"a render with no gateway image", "Values.BdGatewayDoltSQLCredentialSecret", func(v *Values) { v.BdGatewayImage = "" }},
		{"the requirement with no name", "Values.BdGatewayRequireDoltSQLCredential", func(v *Values) {
			v.BdGatewayDoltSQLCredentialSecret = ""
			v.BdGatewayRequireDoltSQLCredential = true
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := bdGatewayDoltSQLCredentialValues(t)
			tc.mutate(&v)
			m, err := Build(v)
			if err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("Build = %v, want a refusal naming %s", err, tc.field)
			}
			if m.BdGatewayDeployment.Kind != "" {
				t.Errorf("a refused Build returned a gateway Deployment")
			}
		})
	}
}

// TestBdGatewayDoltSQLCredentialRequirement holds the requirement with a name to a render:
// the requirement is refused only when no name is set.
func TestBdGatewayDoltSQLCredentialRequirement(t *testing.T) {
	t.Parallel()
	v := bdGatewayDoltSQLCredentialValues(t)
	v.BdGatewayRequireDoltSQLCredential = true
	if _, err := Build(v); err != nil {
		t.Errorf("Build with the requirement and a name = %v, want a render", err)
	}
}

// TestBdGatewayDoltSQLCredentialSecretName holds the Secret's name in the gateway's
// Secret-names list when the gateway image is set, and holds none in the list otherwise.
func TestBdGatewayDoltSQLCredentialSecretName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(*Values)
		listed bool
	}{
		{"the image set lists the Secret", func(*Values) {}, true},
		{"an empty name lists nothing", func(v *Values) { v.BdGatewayDoltSQLCredentialSecret = "" }, false},
		{"an empty image lists nothing", func(v *Values) { v.BdGatewayImage = "" }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := bdGatewayDoltSQLCredentialValues(t)
			tc.mutate(&v)
			got := slices.Contains(bdGatewaySecretNames(v), testBdGatewayDoltSQLCredentialSecret)
			if got != tc.listed {
				t.Errorf("bdGatewaySecretNames lists the sql credential Secret = %t, want %t", got, tc.listed)
			}
		})
	}
}

// TestBdGatewayDoltSQLCredentialRole holds the Secret's name in the deployer's Secret-names Role.
func TestBdGatewayDoltSQLCredentialRole(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, bdGatewayDoltSQLCredentialValues(t))
	if len(m.SecretNamesRole.Rules) != 1 || !slices.Contains(m.SecretNamesRole.Rules[0].ResourceNames, testBdGatewayDoltSQLCredentialSecret) {
		t.Errorf("the Secret-names Role is %+v, want %q among its names", m.SecretNamesRole, testBdGatewayDoltSQLCredentialSecret)
	}
}

// TestBdGatewayDoltSQLCredentialOff holds a render with the name empty and the requirement
// false to the goldens: the gateway's Deployment, Service and claim, and the deployer's
// Secret-names Role.
func TestBdGatewayDoltSQLCredentialOff(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(packageDir(t), "testdata")
	v := bdGatewayWorkloadValues(t)
	v.BdGatewayDoltSQLCredentialSecret = ""
	v.BdGatewayRequireDoltSQLCredential = false
	m := mustBuild(t, v)
	compareGolden(t, dir, "deployment-bd-gateway.yaml", document(t, m.BdGatewayDeployment))
	compareGolden(t, dir, "service-bd-gateway.yaml", document(t, m.BdGatewayService))
	compareGolden(t, dir, "bd-gateway-workspace-claim.yaml", document(t, m.BdGatewayClaim))

	compareGolden(t, dir, "role-deployer-secret-names.yaml", document(t, mustBuild(t, goldenValues(t)).SecretNamesRole))
}
