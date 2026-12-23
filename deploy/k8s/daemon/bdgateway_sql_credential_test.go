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

// testBdGatewayDoltSQLCredentialServeFlag is the serve argument that names the sql
// credential's file, spelled out so a renamed constant cannot pass the test.
const testBdGatewayDoltSQLCredentialServeFlag = "--dolt-sql-credential-file=/run/bdgw/dolt-sql/credentials"

// countArg returns how many times arg appears in args.
func countArg(args []string, arg string) int {
	n := 0
	for _, a := range args {
		if a == arg {
			n++
		}
	}
	return n
}

// TestBdGatewayDoltSQLCredentialSecretVolume holds the sql credential's Secret volume to
// the group-readable mode and to its one key, so the init container reads only the credential.
func TestBdGatewayDoltSQLCredentialSecretVolume(t *testing.T) {
	t.Parallel()
	pod := mustBuild(t, bdGatewayDoltSQLCredentialValues(t)).BdGatewayDeployment.Spec.Template.Spec
	secret := renderVolume(pod, BdGatewayDoltSQLCredentialSecretVolume)
	switch {
	case secret == nil || secret.Secret == nil:
		t.Fatalf("the gateway pod has no sql credential Secret volume: %+v", pod.Volumes)
	case secret.Secret.SecretName != testBdGatewayDoltSQLCredentialSecret:
		t.Errorf("the sql credential Secret volume names %q, want %q", secret.Secret.SecretName, testBdGatewayDoltSQLCredentialSecret)
	case secret.Secret.DefaultMode == nil || *secret.Secret.DefaultMode != 0o440:
		t.Errorf("the sql credential Secret volume's mode is not 0440, so the init container's fsGroup cannot read it")
	case len(secret.Secret.Items) != 1 || secret.Secret.Items[0].Key != bdGatewayDoltCredentialKey || secret.Secret.Items[0].Path != bdGatewayDoltCredentialKey:
		t.Errorf("the sql credential Secret mounts %+v, want only the %q key", secret.Secret.Items, bdGatewayDoltCredentialKey)
	}
}

// TestBdGatewayDoltSQLCredentialInitCopy holds the init container to copying the sql
// credential at 0600 into its own emptyDir: the Secret read-only, the copy writable.
func TestBdGatewayDoltSQLCredentialInitCopy(t *testing.T) {
	t.Parallel()
	pod := mustBuild(t, bdGatewayDoltSQLCredentialValues(t)).BdGatewayDeployment.Spec.Template.Spec
	if len(pod.InitContainers) != 1 || pod.InitContainers[0].Name != bdGatewayTokenInit {
		t.Fatalf("the gateway init containers are %+v, want one named %s", pod.InitContainers, bdGatewayTokenInit)
	}
	tokenInit := pod.InitContainers[0]
	if cmd := strings.Join(tokenInit.Command, " "); !strings.Contains(cmd, "cp /dolt-sql-secrets/* /dolt-sql/ && chmod 0600 /dolt-sql/*") {
		t.Errorf("the init command is\n%s\nwant it to copy the sql credential to /dolt-sql at 0600", cmd)
	}
	var secretMount, copyMount *VolumeMount
	for i := range tokenInit.VolumeMounts {
		switch tokenInit.VolumeMounts[i].Name {
		case BdGatewayDoltSQLCredentialSecretVolume:
			secretMount = &tokenInit.VolumeMounts[i]
		case bdGatewayDoltSQLCredentialVolume:
			copyMount = &tokenInit.VolumeMounts[i]
		}
	}
	if secretMount == nil || !secretMount.ReadOnly {
		t.Errorf("the init container does not mount the sql credential Secret read-only: %+v", tokenInit.VolumeMounts)
	}
	if copyMount == nil || copyMount.ReadOnly || copyMount.MountPath != "/dolt-sql" {
		t.Errorf("the init container does not mount the sql credential copy writable at /dolt-sql: %+v", tokenInit.VolumeMounts)
	}
	if vol := renderVolume(pod, bdGatewayDoltSQLCredentialVolume); vol == nil || vol.EmptyDir == nil {
		t.Errorf("the gateway pod has no emptyDir for the 0600 sql credential copy: %+v", pod.Volumes)
	}
}

// TestBdGatewayDoltSQLCredentialMount holds the gateway container to the 0600 copy, mounted
// read-only at the directory the serve command reads, and never to the Secret.
func TestBdGatewayDoltSQLCredentialMount(t *testing.T) {
	t.Parallel()
	gateway := mustBuild(t, bdGatewayDoltSQLCredentialValues(t)).BdGatewayDeployment.Spec.Template.Spec.Containers[0]
	if slices.ContainsFunc(gateway.VolumeMounts, func(mount VolumeMount) bool { return mount.Name == BdGatewayDoltSQLCredentialSecretVolume }) {
		t.Errorf("the gateway container mounts the sql credential Secret; it must read only the 0600 copy")
	}
	i := slices.IndexFunc(gateway.VolumeMounts, func(mount VolumeMount) bool { return mount.Name == bdGatewayDoltSQLCredentialVolume })
	if i < 0 || gateway.VolumeMounts[i].MountPath != "/run/bdgw/dolt-sql" || !gateway.VolumeMounts[i].ReadOnly {
		t.Errorf("the gateway does not mount the 0600 sql credential copy read-only at /run/bdgw/dolt-sql: %+v", gateway.VolumeMounts)
	}
}

// TestBdGatewayDoltSQLCredentialServeFlag holds the serve command to one
// --dolt-sql-credential-file that names the copy's file.
func TestBdGatewayDoltSQLCredentialServeFlag(t *testing.T) {
	t.Parallel()
	cmd := mustBuild(t, bdGatewayDoltSQLCredentialValues(t)).BdGatewayDeployment.Spec.Template.Spec.Containers[0].Command
	if n := countArg(cmd, testBdGatewayDoltSQLCredentialServeFlag); n != 1 {
		t.Errorf("the serve command carries %s %d times, want once: %v", testBdGatewayDoltSQLCredentialServeFlag, n, cmd)
	}
}

// TestBdGatewayDoltSQLCredentialRequireFlag holds --require-dolt-sql-credential to the
// requirement: the serve command carries it once when the value is set, and not at all when not.
func TestBdGatewayDoltSQLCredentialRequireFlag(t *testing.T) {
	t.Parallel()
	const flag = "--require-dolt-sql-credential"
	tests := []struct {
		name    string
		require bool
		want    int
	}{
		{"the requirement set carries the flag once", true, 1},
		{"the requirement unset carries no flag", false, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := bdGatewayDoltSQLCredentialValues(t)
			v.BdGatewayRequireDoltSQLCredential = tc.require
			cmd := mustBuild(t, v).BdGatewayDeployment.Spec.Template.Spec.Containers[0].Command
			if n := countArg(cmd, flag); n != tc.want {
				t.Errorf("the serve command carries %s %d times, want %d: %v", flag, n, tc.want, cmd)
			}
		})
	}
}

// TestBdGatewayDoltSQLCredentialRequireFlagPlacement holds --require-dolt-sql-credential to
// the argument right after the file flag.
func TestBdGatewayDoltSQLCredentialRequireFlagPlacement(t *testing.T) {
	t.Parallel()
	v := bdGatewayDoltSQLCredentialValues(t)
	v.BdGatewayRequireDoltSQLCredential = true
	cmd := mustBuild(t, v).BdGatewayDeployment.Spec.Template.Spec.Containers[0].Command
	i := slices.Index(cmd, testBdGatewayDoltSQLCredentialServeFlag)
	if i < 0 || i+1 >= len(cmd) || cmd[i+1] != "--require-dolt-sql-credential" {
		t.Errorf("the serve command %v does not carry --require-dolt-sql-credential right after the file flag", cmd)
	}
}

// TestBdGatewayDoltSQLCredentialProbe holds the readiness probe to neither sql credential
// flag, with the requirement set, since the probe runs no sql.
func TestBdGatewayDoltSQLCredentialProbe(t *testing.T) {
	t.Parallel()
	v := bdGatewayDoltSQLCredentialValues(t)
	v.BdGatewayRequireDoltSQLCredential = true
	probe := readinessCommand(t, mustBuild(t, v).BdGatewayDeployment.Spec.Template.Spec)
	if slices.ContainsFunc(probe, func(arg string) bool {
		return strings.HasPrefix(arg, "--dolt-sql-credential-file") || arg == "--require-dolt-sql-credential"
	}) {
		t.Errorf("the readiness probe passes %v, want neither sql credential flag", probe)
	}
}

// TestBdGatewayDoltSQLCredentialWithDolt holds the Dolt credential's own rows to a render
// with both credentials set: its Secret volume, copy, mount and serve flag, as its render
// test holds them alone. The sql credential's rows sit beside them.
func TestBdGatewayDoltSQLCredentialWithDolt(t *testing.T) {
	t.Parallel()
	v := bdGatewayDoltSQLCredentialValues(t)
	v.BdGatewayDoltCredentialSecret = testBdGatewayDoltCredentialSecret
	pod := mustBuild(t, v).BdGatewayDeployment.Spec.Template.Spec
	gateway := pod.Containers[0]

	secret := renderVolume(pod, BdGatewayDoltCredentialSecretVolume)
	if secret == nil || secret.Secret == nil || secret.Secret.SecretName != testBdGatewayDoltCredentialSecret ||
		secret.Secret.DefaultMode == nil || *secret.Secret.DefaultMode != 0o440 ||
		len(secret.Secret.Items) != 1 || secret.Secret.Items[0].Key != bdGatewayDoltCredentialKey {
		t.Errorf("the Dolt credential Secret volume is %+v, want the Dolt Secret at 0440 with only the %q key", secret, bdGatewayDoltCredentialKey)
	}
	if vol := renderVolume(pod, bdGatewayDoltCredentialVolume); vol == nil || vol.EmptyDir == nil {
		t.Errorf("the gateway pod has no emptyDir for the 0600 Dolt credential copy: %+v", pod.Volumes)
	}
	if len(pod.InitContainers) != 1 {
		t.Fatalf("the gateway has %d init containers, want the token copy", len(pod.InitContainers))
	}
	cmd := strings.Join(pod.InitContainers[0].Command, " ")
	for _, want := range []string{"cp /dolt-secrets/* /dolt/ && chmod 0600 /dolt/*", "cp /dolt-sql-secrets/* /dolt-sql/ && chmod 0600 /dolt-sql/*"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("the init command is\n%s\nwant it to contain %q", cmd, want)
		}
	}

	i := slices.IndexFunc(gateway.VolumeMounts, func(mount VolumeMount) bool { return mount.Name == bdGatewayDoltCredentialVolume })
	if i < 0 || gateway.VolumeMounts[i].MountPath != bdGatewayDoltCredentialDir || !gateway.VolumeMounts[i].ReadOnly {
		t.Errorf("the gateway does not mount the 0600 Dolt credential copy read-only at %s: %+v", bdGatewayDoltCredentialDir, gateway.VolumeMounts)
	}
	doltFlag := "--dolt-credential-file=" + bdGatewayDoltCredentialPath
	if n := countArg(gateway.Command, doltFlag); n != 1 {
		t.Errorf("the serve command carries %s %d times, want once: %v", doltFlag, n, gateway.Command)
	}
	if probe := readinessCommand(t, pod); !slices.Contains(probe, doltFlag) {
		t.Errorf("the readiness probe command %v does not carry %s", probe, doltFlag)
	}
}
