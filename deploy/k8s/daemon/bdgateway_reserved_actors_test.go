package daemon

import (
	"path/filepath"
	"reflect"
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
	v := bdGatewayWorkloadValues(t)
	v.BdGatewayReservedActorsSecret = ""
	m := mustBuild(t, v)
	compareGolden(t, dir, "deployment-bd-gateway.yaml", document(t, m.BdGatewayDeployment))
	compareGolden(t, dir, "service-bd-gateway.yaml", document(t, m.BdGatewayService))
	compareGolden(t, dir, "bd-gateway-workspace-claim.yaml", document(t, m.BdGatewayClaim))

	compareGolden(t, dir, "role-deployer-secret-names.yaml", document(t, mustBuild(t, goldenValues(t)).SecretNamesRole))
}

// TestBdGatewayReservedActorsVolume holds the reserved-actors volume to the Secret at mode
// 0440 with only the list's key, the one the gateway reads through fsGroup.
func TestBdGatewayReservedActorsVolume(t *testing.T) {
	t.Parallel()
	pod := mustBuild(t, bdGatewayReservedActorsValues(t)).BdGatewayDeployment.Spec.Template.Spec
	vol := renderVolume(pod, BdGatewayReservedActorsSecretVolume)
	want := []KeyToPath{{Key: BdGatewayReservedActorsKey, Path: BdGatewayReservedActorsKey}}
	if vol == nil || vol.Secret == nil || vol.Secret.SecretName != testBdGatewayReservedActorsSecret ||
		vol.Secret.DefaultMode == nil || *vol.Secret.DefaultMode != 0o440 || !reflect.DeepEqual(vol.Secret.Items, want) {
		t.Errorf("the reserved-actors volume is %+v, want the Secret at 0440 with only the %q key", vol, BdGatewayReservedActorsKey)
	}
}

// TestBdGatewayReservedActorsMount holds the gateway's mount of that volume to read-only at
// the reserved directory, and holds the init container to the one a render without the
// Secret builds: the list is read directly, with no copy.
func TestBdGatewayReservedActorsMount(t *testing.T) {
	t.Parallel()
	pod := mustBuild(t, bdGatewayReservedActorsValues(t)).BdGatewayDeployment.Spec.Template.Spec
	off := mustBuild(t, bdGatewayWorkloadValues(t)).BdGatewayDeployment.Spec.Template.Spec

	gateway := pod.Containers[0]
	i := slices.IndexFunc(gateway.VolumeMounts, func(m VolumeMount) bool { return m.Name == BdGatewayReservedActorsSecretVolume })
	if i < 0 || gateway.VolumeMounts[i].MountPath != bdGatewayReservedDir || !gateway.VolumeMounts[i].ReadOnly {
		t.Errorf("the gateway does not mount the reserved-actors Secret read-only at %s: %+v", bdGatewayReservedDir, gateway.VolumeMounts)
	}
	if !reflect.DeepEqual(pod.InitContainers, off.InitContainers) {
		t.Errorf("the init containers are %+v, want the render without the Secret's %+v", pod.InitContainers, off.InitContainers)
	}
}

// TestBdGatewayReservedActorsServeArg holds the serve command to the reserved-actors flag
// once, naming the file, and after --push-addr and any --max-concurrent. The readiness
// probe carries no such flag.
func TestBdGatewayReservedActorsServeArg(t *testing.T) {
	t.Parallel()
	const flag = "--reserved-actors-file"
	tests := []struct {
		name          string
		maxConcurrent int
	}{
		{"no concurrency cap", 0},
		{"a concurrency cap", 6},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := bdGatewayReservedActorsValues(t)
			v.BdGatewayMaxConcurrent = tc.maxConcurrent
			gateway := mustBuild(t, v).BdGatewayDeployment.Spec.Template.Spec.Containers[0]
			cmd := gateway.Command
			n := 0
			for _, a := range cmd {
				if a == flag {
					n++
				}
			}
			if n != 1 {
				t.Fatalf("the serve command carries %s %d times, want once: %v", flag, n, cmd)
			}
			i := slices.Index(cmd, flag)
			if i+1 >= len(cmd) || cmd[i+1] != bdGatewayReservedActorsPath {
				t.Errorf("the serve command names no file after %s, want %q: %v", flag, bdGatewayReservedActorsPath, cmd)
			}
			if p := slices.Index(cmd, "--push-addr"); p < 0 || i < p+2 {
				t.Errorf("%s sits at %d, want after --push-addr at %d: %v", flag, i, p, cmd)
			}
			if tc.maxConcurrent > 0 {
				if m := slices.Index(cmd, "--max-concurrent"); m < 0 || i < m+2 {
					t.Errorf("%s sits at %d, want after --max-concurrent at %d: %v", flag, i, m, cmd)
				}
			}
			if slices.Contains(gateway.ReadinessProbe.Exec.Command, flag) {
				t.Errorf("the readiness probe carries %s; bdgw ready takes no such flag: %v", flag, gateway.ReadinessProbe.Exec.Command)
			}
		})
	}
}

// TestBdGatewayReservedActorsAbsent holds a render with the value empty to no reserved-actors
// volume, mount or argument.
func TestBdGatewayReservedActorsAbsent(t *testing.T) {
	t.Parallel()
	pod := mustBuild(t, bdGatewayWorkloadValues(t)).BdGatewayDeployment.Spec.Template.Spec
	if renderVolume(pod, BdGatewayReservedActorsSecretVolume) != nil {
		t.Errorf("a render with no reserved-actors Secret carries a reserved-actors volume")
	}
	gateway := pod.Containers[0]
	if slices.ContainsFunc(gateway.VolumeMounts, func(m VolumeMount) bool { return m.Name == BdGatewayReservedActorsSecretVolume }) {
		t.Errorf("a render with no reserved-actors Secret mounts the volume: %+v", gateway.VolumeMounts)
	}
	if slices.Contains(gateway.Command, "--reserved-actors-file") {
		t.Errorf("a render with no reserved-actors Secret passes --reserved-actors-file: %v", gateway.Command)
	}
}
