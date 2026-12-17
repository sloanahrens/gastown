package daemon

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testBdGatewayTrackerTokenSecret is the tracker token Secret name the tests render.
const testBdGatewayTrackerTokenSecret = "bd-gateway-tracker-token"

// bdGatewayTrackerTokenValues is bdGatewayWorkloadValues with the tracker token on.
func bdGatewayTrackerTokenValues(t *testing.T) Values {
	t.Helper()
	v := bdGatewayWorkloadValues(t)
	v.Tracker = true
	v.TrackerDSNSecret = "town-tracker-dsn"
	v.BdGatewayTrackerTokenSecret = testBdGatewayTrackerTokenSecret
	return v
}

// TestBdGatewayTrackerTokenEnv holds the gateway's environment to the three tracker settings.
func TestBdGatewayTrackerTokenEnv(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, bdGatewayTrackerTokenValues(t))
	got := map[string]string{}
	for _, e := range m.BdGatewayDeployment.Spec.Template.Spec.Containers[0].Env {
		got[e.Name] = e.Value
	}
	want := map[string]string{
		TrackerURLEnv:           trackerURL(),
		TrackerAllowHTTPHostEnv: TrackerName,
		TrackerTokenFileEnv:     bdGatewayTrackerTokenPath,
	}
	if !maps.Equal(got, want) {
		t.Errorf("the gateway environment = %v, want %v", got, want)
	}
}

// TestBdGatewayTrackerTokenCopy holds the token's path from the 0440 Secret, through the
// 0600 copy, to the read-only mount that TRACKER_TOKEN_FILE sits in.
func TestBdGatewayTrackerTokenCopy(t *testing.T) {
	t.Parallel()
	pod := mustBuild(t, bdGatewayTrackerTokenValues(t)).BdGatewayDeployment.Spec.Template.Spec

	secret := renderVolume(pod, bdGatewayTrackerTokenSecretVolume)
	if secret == nil || secret.Secret == nil || secret.Secret.SecretName != testBdGatewayTrackerTokenSecret ||
		secret.Secret.DefaultMode == nil || *secret.Secret.DefaultMode != 0o440 ||
		len(secret.Secret.Items) != 1 || secret.Secret.Items[0].Key != BdGatewayTokenKey {
		t.Errorf("the tracker token volume is %+v, want the token Secret at 0440 with only the %q key", secret, BdGatewayTokenKey)
	}
	if renderVolume(pod, bdGatewayTrackerTokenVolume) == nil {
		t.Errorf("the gateway pod has no volume for the 0600 tracker token copy")
	}

	if len(pod.InitContainers) != 1 {
		t.Fatalf("the gateway has %d init containers, want the token copy", len(pod.InitContainers))
	}
	if cmd := strings.Join(pod.InitContainers[0].Command, " "); !strings.Contains(cmd, "cp /tracker-secrets/* /tracker/ && chmod 0600 /tracker/*") {
		t.Errorf("the init command is %q, want it to copy the tracker token at 0600", cmd)
	}

	gateway := pod.Containers[0]
	if slices.ContainsFunc(gateway.VolumeMounts, func(m VolumeMount) bool { return m.Name == bdGatewayTrackerTokenSecretVolume }) {
		t.Errorf("the gateway mounts the tracker token Secret; it must read only the 0600 copy")
	}
	i := slices.IndexFunc(gateway.VolumeMounts, func(m VolumeMount) bool { return m.Name == bdGatewayTrackerTokenVolume })
	if i < 0 || gateway.VolumeMounts[i].MountPath != bdGatewayTrackerDir || !gateway.VolumeMounts[i].ReadOnly {
		t.Fatalf("the gateway does not mount the 0600 tracker token copy read-only at %s: %+v", bdGatewayTrackerDir, gateway.VolumeMounts)
	}
	if dir := filepath.Dir(bdGatewayTrackerTokenPath); dir != gateway.VolumeMounts[i].MountPath {
		t.Errorf("TRACKER_TOKEN_FILE sits in %q, want the copy's mount %q", dir, gateway.VolumeMounts[i].MountPath)
	}
}

// TestBdGatewayTrackerTokenSecretName holds the token Secret's name in the deployer's list.
func TestBdGatewayTrackerTokenSecretName(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, bdGatewayTrackerTokenValues(t))
	if len(m.SecretNamesRole.Rules) != 1 || !slices.Contains(m.SecretNamesRole.Rules[0].ResourceNames, testBdGatewayTrackerTokenSecret) {
		t.Errorf("the Secret-names Role is %+v, want %q among its names", m.SecretNamesRole, testBdGatewayTrackerTokenSecret)
	}
}

// TestBdGatewayTrackerTokenOff holds a render with the value empty, tracker on, to the golden.
func TestBdGatewayTrackerTokenOff(t *testing.T) {
	t.Parallel()
	v := bdGatewayWorkloadValues(t)
	v.Tracker = true
	v.TrackerDSNSecret = "town-tracker-dsn"
	m := mustBuild(t, v)
	compareGolden(t, filepath.Join(packageDir(t), "testdata"), "deployment-bd-gateway.yaml", document(t, m.BdGatewayDeployment))

	pod := m.BdGatewayDeployment.Spec.Template.Spec
	if env := pod.Containers[0].Env; len(env) != 0 {
		t.Errorf("a render with no tracker token Secret sets the gateway environment %+v", env)
	}
	if renderVolume(pod, bdGatewayTrackerTokenSecretVolume) != nil || renderVolume(pod, bdGatewayTrackerTokenVolume) != nil {
		t.Errorf("a render with no tracker token Secret carries a tracker token volume")
	}
}

// TestBdGatewayTrackerTokenRefusals drives the value's three refusals, each naming the field.
func TestBdGatewayTrackerTokenRefusals(t *testing.T) {
	t.Parallel()
	const field = "Values.BdGatewayTrackerTokenSecret"
	tests := []struct {
		name   string
		mutate func(*Values)
	}{
		{"a name that is not a DNS-1123 subdomain", func(v *Values) { v.BdGatewayTrackerTokenSecret = "Bd_Tracker_Token" }},
		{"a render with no tracker", func(v *Values) {
			v.Tracker = false
			v.TrackerDSNSecret = ""
		}},
		{"a render with no gateway image", func(v *Values) { v.BdGatewayImage = "" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := bdGatewayTrackerTokenValues(t)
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
