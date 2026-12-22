package daemon

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testBdGatewayReservedActorsSecret is the reserved-actors Secret name the tests render.
const testBdGatewayReservedActorsSecret = "bd-gateway-reserved-actors"

// bdGatewayReservedActorsValues is bdGatewayWorkloadValues with the reserved-actors Secret named.
func bdGatewayReservedActorsValues(t *testing.T) Values {
	t.Helper()
	v := bdGatewayWorkloadValues(t)
	v.BdGatewayReservedActorsSecret = testBdGatewayReservedActorsSecret
	return v
}

// TestBdGatewayReservedActorsRefusals drives the value's two refusals, each naming the
// field and returning no gateway.
func TestBdGatewayReservedActorsRefusals(t *testing.T) {
	t.Parallel()
	const field = "Values.BdGatewayReservedActorsSecret"
	tests := []struct {
		name   string
		mutate func(*Values)
	}{
		{"a name that is not a DNS-1123 subdomain", func(v *Values) { v.BdGatewayReservedActorsSecret = "Reserved_Actors" }},
		{"a render with no gateway image", func(v *Values) { v.BdGatewayImage = "" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := bdGatewayReservedActorsValues(t)
			tc.mutate(&v)
			m, err := Build(v)
			if err == nil || !strings.Contains(err.Error(), field) {
				t.Fatalf("Build = %v, want a refusal naming %s", err, field)
			}
			if m.BdGatewayDeployment.Kind != "" {
				t.Errorf("a refused Build returned a gateway Deployment")
			}
		})
	}
}

// TestBdGatewayReservedActorsSecretName holds the Secret's name in the gateway's
// Secret-names list when the gateway image is set, and holds none in the list otherwise.
func TestBdGatewayReservedActorsSecretName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(*Values)
		listed bool
	}{
		{"the image set lists the Secret", func(*Values) {}, true},
		{"an empty name lists nothing", func(v *Values) { v.BdGatewayReservedActorsSecret = "" }, false},
		{"an empty image lists nothing", func(v *Values) { v.BdGatewayImage = "" }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := bdGatewayReservedActorsValues(t)
			tc.mutate(&v)
			got := slices.Contains(bdGatewaySecretNames(v), testBdGatewayReservedActorsSecret)
			if got != tc.listed {
				t.Errorf("bdGatewaySecretNames lists the reserved-actors Secret = %t, want %t", got, tc.listed)
			}
		})
	}
}

// TestBdGatewayReservedActorsRole holds the Secret's name in the deployer's Secret-names Role.
func TestBdGatewayReservedActorsRole(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, bdGatewayReservedActorsValues(t))
	if len(m.SecretNamesRole.Rules) != 1 || !slices.Contains(m.SecretNamesRole.Rules[0].ResourceNames, testBdGatewayReservedActorsSecret) {
		t.Errorf("the Secret-names Role is %+v, want %q among its names", m.SecretNamesRole, testBdGatewayReservedActorsSecret)
	}
}

// TestBdGatewayReservedActorsPath holds the file the serve command names to its directory,
// a slash and the Secret's key.
func TestBdGatewayReservedActorsPath(t *testing.T) {
	t.Parallel()
	const want = "/run/bdgw/reserved/reserved-actors.json"
	if bdGatewayReservedActorsPath != want || filepath.Dir(bdGatewayReservedActorsPath) != bdGatewayReservedDir {
		t.Errorf("the reserved-actors file is %q, want %q under %q", bdGatewayReservedActorsPath, want, bdGatewayReservedDir)
	}
}

// TestBdGatewayReservedActorsOff holds a render with the value empty to the goldens: the
// gateway's Deployment, Service and claim, and the deployer's Secret-names Role.
func TestBdGatewayReservedActorsOff(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(packageDir(t), "testdata")
	m := mustBuild(t, bdGatewayWorkloadValues(t))
	compareGolden(t, dir, "deployment-bd-gateway.yaml", document(t, m.BdGatewayDeployment))
	compareGolden(t, dir, "service-bd-gateway.yaml", document(t, m.BdGatewayService))
	compareGolden(t, dir, "bd-gateway-workspace-claim.yaml", document(t, m.BdGatewayClaim))

	compareGolden(t, dir, "role-deployer-secret-names.yaml", document(t, mustBuild(t, goldenValues(t)).SecretNamesRole))
}
