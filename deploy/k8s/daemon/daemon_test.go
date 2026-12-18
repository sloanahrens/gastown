package daemon

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/manifestdata"
	"github.com/steveyegge/gastown/internal/templates"
	"github.com/steveyegge/gastown/internal/townstate"
)

// updatingGoldens reports whether -update was passed. The flag is registered in
// TestMain, so no test can change it while another reads it.
func updatingGoldens() bool {
	f := flag.Lookup("update")
	return f != nil && f.Value.String() == "true"
}

// testImage is the digest reference the goldens record, shaped as
// deploy/values/images.yaml writes one.
const testImage = "registry.example.com/gt/gastown-daemon@sha256:" +
	"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// testProxyImage is the digest reference the proxy relays record, shaped the
// same way: another repository, so a test cannot pass the daemon's image off as
// the relay's.
const testProxyImage = "registry.example.com/gt/socat@sha256:" +
	"fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

// goldenValues is the configuration the goldens record: the shipped secrets
// manifest's entries, so a manifest entry with no Secret fails the goldens.
func goldenValues(t *testing.T) Values {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(packageDir(t), "..", "..", "daemon", "secrets.yaml"))
	if err != nil {
		t.Fatalf("reading the secrets manifest: %v", err)
	}
	manifest, err := templates.ParseSecretsManifest(data)
	if err != nil {
		t.Fatalf("parsing the secrets manifest: %v", err)
	}
	return Values{
		ForgejoService:   DefaultForgejoService,
		ForgejoNamespace: DefaultForgejoNamespace,
		Secrets:          manifest.Files,
		Image:            testImage,
		// ProxyImage is a shape fixture: the goldens record the two relays the
		// digest gives the pod, and the digest itself is the overseer's.
		ProxyImage: testProxyImage,
		// Env is a daemon.env entry the compose writer forwards and no rule
		// filters: a plain provider setting the decision table keeps unchanged.
		Env: map[string]string{awsRegionEnv: "us-east-1"},
		// CPU and Memory are a shape fixture, not the daemon's share: the goldens
		// check that requests equal limits and that the units render, and the
		// amount is the caller's. No source records the daemon's measured use (see
		// Values.CPU), so these figures cite nothing and are not a default.
		CPU:                     "2",
		Memory:                  "4Gi",
		OMToken:                 true,
		ForgeHost:               "forgejo:3000",
		CloudCheckKey:           true,
		ConfirmContainerStopped: true,
		// A shape fixture: any gateway IPv4 renders the one hostAlias, and the
		// address is the caller's (see Values.HostGatewayIP).
		HostGatewayIP: "192.168.5.2",
	}
}

func mustBuild(t *testing.T, v Values) Manifests {
	t.Helper()
	m, err := Build(v)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return m
}

// goldenReporter is the part of testing.T compareGolden reports through, so a
// test can drive the function the golden tests use and observe the failure it
// produces.
type goldenReporter interface {
	Helper()
	Error(args ...any)
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
}

// compareGolden compares got with the golden file dir/file. Under -update it then
// rewrites the file, and the comparison has already failed the run if the golden
// changed, so a rewrite is never a silent pass. The directory is a parameter so a
// test can drive this function against a file it owns instead of testdata.
func compareGolden(t goldenReporter, dir, file string, got []byte) {
	t.Helper()
	filePath := filepath.Join(dir, file)
	want, err := os.ReadFile(filePath)
	switch {
	case err == nil:
	case updatingGoldens() && errors.Is(err, fs.ErrNotExist):
		// A new golden has no old bytes, so the comparison reports it as a change.
	default:
		t.Fatalf("reading %s: %v", filePath, err)
	}
	if msg := goldenMismatch(filePath, got, want); msg != "" {
		if updatingGoldens() {
			msg += "-update rewrites the golden after this comparison; run again without -update to confirm it\n"
		}
		t.Error(msg)
	}
	if updatingGoldens() {
		if err := os.WriteFile(filePath, got, 0o644); err != nil {
			t.Fatalf("writing %s: %v", filePath, err)
		}
	}
}

// goldenMismatch returns the message a golden comparison reports, or "" when got
// is exactly want.
func goldenMismatch(filePath string, got, want []byte) string {
	if bytes.Equal(got, want) {
		return ""
	}
	return fmt.Sprintf("%s does not match the renderer; re-run with -update if the change is intended\n--- %s\n%s--- renderer\n%s", filePath, filePath, want, got)
}

// document encodes one object as a single YAML document.
func document(t *testing.T, v any) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := YAML(&buf, v); err != nil {
		t.Fatalf("encoding the document: %v", err)
	}
	return buf.Bytes()
}

func TestRenderGolden(t *testing.T) {
	t.Parallel()
	v := goldenValues(t)
	m := mustBuild(t, v)
	dir := filepath.Join(packageDir(t), "testdata")

	for _, doc := range []struct {
		file  string
		value any
	}{
		{"namespace.yaml", m.Namespace},
		{"service-account.yaml", m.ServiceAccount},
		{"town-state-claim.yaml", m.TownStateClaim},
		{"landing-work-claim.yaml", m.LandingWorkClaim},
		{"dolt-backup-claim.yaml", m.DoltBackupClaim},
		{"forgejo-service.yaml", m.ForgejoService},
		{"deployment.yaml", m.Deployment},
		{"rolebinding-sweep-runner.yaml", m.SweepRoleBinding},
		{"rolebinding-ci-cache-trim.yaml", m.CacheTrimRoleBinding},
		{"clusterrolebinding-sweep-reader.yaml", m.SweepReaderBinding},
		{"role-deployer-secret-names.yaml", m.SecretNamesRole},
		{"rolebinding-deployer-secret-names.yaml", m.SecretNamesBinding},
	} {
		compareGolden(t, dir, doc.file, document(t, doc.value))
	}
	// One Secret per entry, then the cloud check key's Secret and the
	// daemon-openshell Secret.
	if len(m.Secrets) != len(v.Secrets)+2 {
		t.Fatalf("the renderer wrote %d Secrets for %d manifest entries, want one each, the cloud check key's and the openshell Secret", len(m.Secrets), len(v.Secrets))
	}
	for i, file := range v.Secrets {
		compareGolden(t, dir, "secret-"+file.Name+".yaml", document(t, m.Secrets[i]))
	}
	compareGolden(t, dir, "secret-"+CloudCheckKeySecretName+".yaml", document(t, m.Secrets[len(v.Secrets)]))
	compareGolden(t, dir, "secret-openshell.yaml", document(t, m.Secrets[len(v.Secrets)+1]))
}

// TestRenderWritesTheObjectsInOrder holds the stream's order, which an apply
// reads: the namespace before what lands in it, and each Secret after the
// Service.
func TestRenderWritesTheObjectsInOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		v         Values
		dashboard bool
		tracker   bool
	}{
		{"the live pod", goldenValues(t), false, false},
		{"with the dashboard", dashboardValues(t), true, false},
		{"with the tracker", trackerValues(t), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mustBuild(t, tc.v)
			var out bytes.Buffer
			if err := Render(&out, m); err != nil {
				t.Fatalf("Render: %v", err)
			}
			var got []string
			dec := yaml.NewDecoder(&out)
			for {
				var obj struct {
					Kind     string `yaml:"kind"`
					Metadata struct {
						Name string `yaml:"name"`
					} `yaml:"metadata"`
				}
				err := dec.Decode(&obj)
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("decoding the stream: %v", err)
				}
				got = append(got, obj.Kind+"/"+obj.Metadata.Name)
			}
			want := []string{
				"Namespace/" + DefaultNamespace,
				"ServiceAccount/" + ServiceAccountName,
				"PersistentVolumeClaim/" + TownStateClaim,
				"PersistentVolumeClaim/" + LandingWorkClaim,
				"PersistentVolumeClaim/" + DoltBackupClaim,
				"Service/" + ForgejoName,
			}
			if tc.dashboard {
				want = append(want, "Service/"+DashboardName)
			}
			if tc.tracker {
				want = append(want, "Service/"+TrackerName)
			}
			for _, file := range m.Secrets {
				want = append(want, "Secret/"+file.Metadata.Name)
			}
			want = append(want,
				"Role/"+m.SecretNamesRole.Metadata.Name,
				"RoleBinding/"+m.SecretNamesBinding.Metadata.Name,
			)
			want = append(want, "Deployment/"+Name)
			if tc.dashboard {
				want = append(want, "Deployment/"+DashboardName)
			}
			if tc.tracker {
				want = append(want, "Deployment/"+TrackerName)
			}
			want = append(want,
				"RoleBinding/"+m.SweepRoleBinding.Metadata.Name,
				"RoleBinding/"+m.CacheTrimRoleBinding.Metadata.Name,
				"ClusterRoleBinding/"+m.SweepReaderBinding.Metadata.Name,
			)
			if !slices.Equal(got, want) {
				t.Errorf("Render wrote %q, want %q", got, want)
			}
		})
	}
}

// dashboardValues is the configuration the dashboard goldens record: the golden
// values with the dashboard on, and the Dolt endpoint the daemon carries, so the
// golden shows the two names the pod's environment keeps.
func dashboardValues(t *testing.T) Values {
	t.Helper()
	v := goldenValues(t)
	v.Dashboard = true
	v.Env = map[string]string{
		awsRegionEnv:      "us-east-1",
		doltServerHostEnv: DoltHostName,
		doltServerPortEnv: "3307",
	}
	return v
}

// TestDashboardGolden holds the two objects the dashboard adds, built from
// dashboardValues: the Deployment and the Service.
func TestDashboardGolden(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, dashboardValues(t))
	dir := filepath.Join(packageDir(t), "testdata")
	compareGolden(t, dir, "deployment-dashboard.yaml", document(t, m.DashboardDeployment))
	compareGolden(t, dir, "service-dashboard.yaml", document(t, m.DashboardService))
}

// TestDashboardMountsTheClaimReadOnly walks the dashboard pod: the town state is
// the only claim and it is read-only, the /tmp emptyDir is the only writable
// mount, the ServiceAccount token is not mounted, the viewer token and the ledger
// reader's DSN when listed are the only Secrets, and the pod has no host path.
func TestDashboardMountsTheClaimReadOnly(t *testing.T) {
	t.Parallel()
	pod := mustBuild(t, dashboardValues(t)).DashboardDeployment.Spec.Template.Spec
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Fatalf("the dashboard pod sets automountServiceAccountToken to %v, want false", pod.AutomountServiceAccountToken)
	}
	if len(pod.Containers) != 1 {
		t.Fatalf("the dashboard pod has %d containers, want the dashboard alone", len(pod.Containers))
	}
	ctr := pod.Containers[0]
	volumes := make(map[string]Volume, len(pod.Volumes))
	for _, vol := range pod.Volumes {
		volumes[vol.Name] = vol
	}
	for _, mount := range ctr.VolumeMounts {
		if mount.ReadOnly {
			continue
		}
		if mount.MountPath != DashboardTmpPath || volumes[mount.Name].EmptyDir == nil {
			t.Errorf("the dashboard mounts %s at %s writable; only the emptyDir at %s may be", mount.Name, mount.MountPath, DashboardTmpPath)
		}
	}
	if m := volumeMountAt(ctr.VolumeMounts, TownRootPath); m == nil || m.Name != TownStateClaim || !m.ReadOnly {
		t.Errorf("the town root mount = %+v, want %s read-only", m, TownStateClaim)
	}
	if got := volumeClaim(pod.Volumes, TownStateClaim); got != TownStateClaim {
		t.Errorf("the town-state volume carries claim %q, want %q", got, TownStateClaim)
	}
	viewer := volumeMountAt(ctr.VolumeMounts, dashboardViewerPath)
	if viewer == nil || viewer.SubPath != ViewerTokenFile || !viewer.ReadOnly || viewer.Name != secretVolumeName(ViewerTokenFile) {
		t.Errorf("the viewer mount = %+v, want %s from %s read-only", viewer, ViewerTokenFile, secretVolumeName(ViewerTokenFile))
	}
	if got := volumeSecret(pod.Volumes, secretVolumeName(ViewerTokenFile)); got != SecretNamePrefix+ViewerTokenFile {
		t.Errorf("the viewer volume carries Secret %q, want %q", got, SecretNamePrefix+ViewerTokenFile)
	}
	wantSecrets := 1
	if slices.ContainsFunc(dashboardValues(t).Secrets, func(f manifestdata.SecretFile) bool { return f.Name == ledgerReaderName }) {
		wantSecrets++
	}
	secrets, hostPaths := 0, 0
	for _, vol := range pod.Volumes {
		if vol.Secret != nil {
			secrets++
		}
		if vol.HostPath != nil {
			hostPaths++
		}
	}
	if secrets != wantSecrets {
		t.Errorf("the dashboard pod mounts %d Secrets, want %d: the viewer token and, when listed, the ledger reader's DSN", secrets, wantSecrets)
	}
	if hostPaths != 0 {
		t.Errorf("the dashboard pod has %d host paths, want none", hostPaths)
	}
	if got := podEnvMap(ctr)[ConfigHomeEnv]; got != manifestdata.LiveOpenShellConfigHome {
		t.Errorf("XDG_CONFIG_HOME = %q, want %q, where the viewer token is mounted", got, manifestdata.LiveOpenShellConfigHome)
	}
}

// TestDashboardLedgerReaderMount holds the ledger reader's mount to the render's entry.
func TestDashboardLedgerReaderMount(t *testing.T) {
	t.Parallel()
	for _, listed := range []bool{true, false} {
		t.Run(fmt.Sprintf("listed %v", listed), func(t *testing.T) {
			t.Parallel()
			v := dashboardValues(t)
			if !listed {
				v.Secrets = slices.DeleteFunc(v.Secrets, func(f manifestdata.SecretFile) bool { return f.Name == ledgerReaderName })
			}
			pod := mustBuild(t, v).DashboardDeployment.Spec.Template.Spec
			vol := volumeNamed(pod.Volumes, secretVolumeName(ledgerReaderName))
			mnt := volumeMountAt(pod.Containers[0].VolumeMounts, dashboardLedgerReaderPath)
			if (vol != nil) != listed || (mnt != nil) != listed {
				t.Fatalf("listed %v, but the dashboard has volume %v and mount %v", listed, vol != nil, mnt != nil)
			}
			if listed {
				if vol.Secret == nil || vol.Secret.SecretName != SecretNamePrefix+ledgerReaderName || vol.Secret.DefaultMode == nil || *vol.Secret.DefaultMode != 0o600 {
					t.Errorf("the ledger reader volume = %+v, want the Secret %s at mode 0600", vol, SecretNamePrefix+ledgerReaderName)
				}
				if mnt.Name != secretVolumeName(ledgerReaderName) || mnt.SubPath != ledgerReaderName || !mnt.ReadOnly {
					t.Errorf("the mount at %s = %+v, want the ledger reader's volume, subPath %s, read-only", dashboardLedgerReaderPath, mnt, ledgerReaderName)
				}
			}
		})
	}
}

// TestDashboardMountsTheOMConfig holds the dashboard's om config to Values.OMToken,
// as the daemon's mounts are: with the token set the dashboard reads the om config
// read-only at manifestdata.LiveOMConfigPath, from the same town-state subPath the
// daemon reads it from; with it unset the dashboard mounts nothing there. Either way
// the dashboard mounts no om token, so the Models panel can name the om review
// backend without a write-capable credential.
func TestDashboardMountsTheOMConfig(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		token bool
	}{
		{"with the om token", true},
		{"without the om token", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := dashboardValues(t)
			v.OMToken = tc.token
			ctr := mustBuild(t, v).DashboardDeployment.Spec.Template.Spec.Containers[0]

			m := volumeMountAt(ctr.VolumeMounts, manifestdata.LiveOMConfigPath)
			switch {
			case !tc.token && m != nil:
				t.Errorf("the dashboard mounts %+v at %s with the om token unset, want no om config", *m, manifestdata.LiveOMConfigPath)
			case tc.token && m == nil:
				t.Fatalf("the dashboard mounts nothing at %s with the om token set, want the om config", manifestdata.LiveOMConfigPath)
			case tc.token && (m.Name != TownStateClaim || m.SubPath != OMConfigSubPath || !m.ReadOnly):
				t.Errorf("the om config mount = %+v, want %s subPath %s read-only", *m, TownStateClaim, OMConfigSubPath)
			}
			for _, mount := range ctr.VolumeMounts {
				if mount.MountPath == manifestdata.LiveOMTokenPath || mount.Name == secretVolumeName(OMTokenFile) {
					t.Errorf("the dashboard mounts the om token (%+v), want none: it reads the config alone", mount)
				}
			}
		})
	}
}

// TestDashboardCommandAndProbe holds the command, the two probes and the Service:
// `gt dashboard` on the port with no --bind, both probes curl -f on the index with
// the numbers the bead names, liveness no stricter than readiness, and a
// ClusterIP Service that selects only the dashboard pod and publishes the port.
func TestDashboardCommandAndProbe(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, dashboardValues(t))
	ctr := m.DashboardDeployment.Spec.Template.Spec.Containers[0]
	if !slices.Equal(ctr.Command, []string{"gt"}) {
		t.Errorf("the command = %q, want [gt] so the daemon entrypoint is replaced", ctr.Command)
	}
	if want := []string{"dashboard", "--port", "8787"}; !slices.Equal(ctr.Args, want) {
		t.Errorf("the args = %q, want %q: no --bind, so the page stays on loopback", ctr.Args, want)
	}
	curl := []string{"curl", "-fsS", "-o", "/dev/null", "http://127.0.0.1:8787/"}
	readiness, liveness := ctr.ReadinessProbe, ctr.LivenessProbe
	if readiness == nil || liveness == nil {
		t.Fatalf("the probes = %+v and %+v, want both set", readiness, liveness)
	}
	if !slices.Equal(readiness.Exec.Command, curl) || !slices.Equal(liveness.Exec.Command, curl) {
		t.Errorf("the probes run %q and %q, want %q for both", readiness.Exec.Command, liveness.Exec.Command, curl)
	}
	if *readiness != (Probe{Exec: readiness.Exec, InitialDelaySeconds: 20, PeriodSeconds: 15, TimeoutSeconds: 10, FailureThreshold: 3}) {
		t.Errorf("the readiness numbers = %+v, want initial 20, period 15, timeout 10, failure 3", *readiness)
	}
	if *liveness != (Probe{Exec: liveness.Exec, InitialDelaySeconds: 60, PeriodSeconds: 60, TimeoutSeconds: 15, FailureThreshold: 5}) {
		t.Errorf("the liveness numbers = %+v, want initial 60, period 60, timeout 15, failure 5", *liveness)
	}
	if liveness.InitialDelaySeconds < readiness.InitialDelaySeconds || liveness.PeriodSeconds < readiness.PeriodSeconds ||
		liveness.TimeoutSeconds < readiness.TimeoutSeconds || liveness.FailureThreshold < readiness.FailureThreshold {
		t.Errorf("liveness %+v is stricter than readiness %+v", *liveness, *readiness)
	}

	svc := m.DashboardService
	if svc.Kind != "Service" || svc.Spec.Type != "ClusterIP" || svc.Spec.ExternalName != "" {
		t.Errorf("the dashboard Service = %+v, want a ClusterIP Service with no external name", svc.Spec)
	}
	if len(svc.Spec.Ports) != 1 || svc.Spec.Ports[0].Port != DashboardPort {
		t.Errorf("the dashboard Service publishes %+v, want port %d", svc.Spec.Ports, DashboardPort)
	}
	pod := m.DashboardDeployment.Spec.Template.Metadata.Labels
	for k, want := range svc.Spec.Selector {
		if pod[k] != want {
			t.Errorf("the Service selects %s=%s, which the dashboard pod (%v) does not carry", k, want, pod)
		}
	}
	// The daemon's pods must not carry the dashboard's selector, or its Service
	// would publish the daemon too, and the daemon's Deployment would adopt the pod.
	daemonPod := m.Deployment.Spec.Template.Metadata.Labels
	for k, want := range svc.Spec.Selector {
		if daemonPod[k] == want {
			t.Errorf("the daemon pod carries the Service's selector %s=%s", k, want)
		}
	}
	for k, want := range m.Deployment.Spec.Selector.MatchLabels {
		if pod[k] == want {
			t.Errorf("the dashboard pod carries the daemon's selector %s=%s", k, want)
		}
	}
}

// TestDashboardEnvEqualsTheDaemonEnv holds the dashboard's environment to the
// daemon's but for the story-points embedder endpoint: both come from the shared
// environment helper, so every other name and value agrees, and both carry the
// container mode that resolves Dolt to the container host. The weekly retrain is
// the daemon's alone, so the dashboard carries no STORYPOINTS_EMBED_URL (gt-mu7e87).
func TestDashboardEnvEqualsTheDaemonEnv(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, dashboardValues(t))
	daemon := m.Deployment.Spec.Template.Spec.Containers[0]
	dash := m.DashboardDeployment.Spec.Template.Spec.Containers[0]
	if got := envValuesNamed(daemon, storypointsEmbedURLEnv); len(got) != 1 || got[0] != StorypointsEmbedURL {
		t.Errorf("the daemon carries %s = %q, want one value %q", storypointsEmbedURLEnv, got, StorypointsEmbedURL)
	}
	if got := envValuesNamed(dash, storypointsEmbedURLEnv); len(got) != 0 {
		t.Errorf("the dashboard carries %s = %q, want none: it runs no retrain", storypointsEmbedURLEnv, got)
	}
	var daemonEnv []EnvVar
	for _, e := range daemon.Env {
		if e.Name != storypointsEmbedURLEnv {
			daemonEnv = append(daemonEnv, e)
		}
	}
	if !slices.Equal(daemonEnv, dash.Env) {
		t.Errorf("the dashboard environment = %+v, want the daemon's less %s: %+v", dash.Env, storypointsEmbedURLEnv, daemonEnv)
	}
	for _, name := range []string{ContainerModeEnv, doltServerHostEnv, doltServerPortEnv} {
		if got := envValuesNamed(dash, name); len(got) != 1 {
			t.Errorf("the dashboard carries %s %q, want one value", name, got)
		}
	}
	if got := podEnvMap(dash)[ContainerModeEnv]; got != SupervisorContainer {
		t.Errorf("the dashboard sets %s=%q, want %q", ContainerModeEnv, got, SupervisorContainer)
	}
	if got := podEnvMap(dash)[doltServerHostEnv]; got != DoltHostName {
		t.Errorf("the dashboard sets %s=%q, want %q", doltServerHostEnv, got, DoltHostName)
	}
	if got := podEnvMap(dash)[doltServerPortEnv]; got != "3307" {
		t.Errorf("the dashboard sets %s=%q, want 3307", doltServerPortEnv, got)
	}
}

// TestDashboardRefusals drives each refusal the dashboard values have: the
// dashboard with a rehearsal, with no viewer entry, and a viewer entry whose
// mode is not private. Each names the value at fault.
func TestDashboardRefusals(t *testing.T) {
	t.Parallel()
	rehearsal := rehearsalValues(t)
	rehearsal.Dashboard = true
	noViewer := dashboardValues(t)
	noViewer.Secrets = withoutSecret(noViewer.Secrets, ViewerTokenFile)
	badMode := dashboardValues(t)
	for i := range badMode.Secrets {
		if badMode.Secrets[i].Name == ViewerTokenFile {
			badMode.Secrets[i].Mode = "0644"
		}
	}
	badReader := dashboardValues(t)
	badReader.Secrets[slices.IndexFunc(badReader.Secrets, func(f manifestdata.SecretFile) bool { return f.Name == ledgerReaderName })].Mode = "0640"
	for _, tc := range []struct {
		name string
		v    Values
		want string
	}{
		{"a rehearsal", rehearsal, "Values.Rehearsal"},
		{"no viewer entry", noViewer, ViewerTokenFile},
		{"a viewer entry with a mode that is not private", badMode, ViewerTokenFile},
		{"a ledger reader entry with a mode that is not private", badReader, ledgerReaderName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Build(tc.v)
			if err == nil {
				t.Fatalf("Build accepted %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Build refused %s with %q, want the error to name %q", tc.name, err, tc.want)
			}
		})
	}
	// Build validates before it builds, so the dashboard's own volume builder is
	// the one place a missing viewer entry reaches it.
	if _, err := dashboardVolumes(noViewer); err == nil || !strings.Contains(err.Error(), ViewerTokenFile) {
		t.Errorf("dashboardVolumes without the viewer entry = %v, want a refusal naming %s", err, ViewerTokenFile)
	}
}

// trackerValues is the configuration the tracker tests record: the golden values
// with the tracker on and the DSN Secret's name.
func trackerValues(t *testing.T) Values {
	t.Helper()
	v := goldenValues(t)
	v.Tracker = true
	v.TrackerDSNSecret = "town-tracker-dsn"
	return v
}

// TestDaemonDeploymentCarriesTheTrackerURL holds TRACKER_URL to the tracker
// mode: with Values.Tracker set the daemon container carries exactly one, the
// trackerd Service in the pod's own namespace; without it, the container
// carries none.
func TestDaemonDeploymentCarriesTheTrackerURL(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		values Values
		want   []string
	}{
		{"with the tracker", trackerValues(t), []string{"http://trackerd:7433"}},
		{"without the tracker", goldenValues(t), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctr := mustBuild(t, tc.values).Deployment.Spec.Template.Spec.Containers[0]
			if got := envValuesNamed(ctr, TrackerURLEnv); !slices.Equal(got, tc.want) {
				t.Errorf("the daemon container carries %s = %q, want exactly %q", TrackerURLEnv, got, tc.want)
			}
		})
	}
}

// TestDaemonNoTrackerURLWithTheTracker holds Values.NoTrackerURL to its one
// effect: with the tracker rendered and the switch set, trackerd is still built
// and the daemon container carries no TRACKER_URL. The control row, the same
// render with the switch unset, shows the switch is what removes the name.
func TestDaemonNoTrackerURLWithTheTracker(t *testing.T) {
	t.Parallel()

	held := trackerValues(t)
	held.NoTrackerURL = true
	for _, tc := range []struct {
		name   string
		values Values
		want   []string
	}{
		{"the switch set", held, nil},
		{"the switch unset", trackerValues(t), []string{"http://trackerd:7433"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			built := mustBuild(t, tc.values)
			if built.TrackerDeployment.Kind == "" {
				t.Fatalf("the tracker is not rendered with %s, so the daemon's env proves nothing", tc.name)
			}
			ctr := built.Deployment.Spec.Template.Spec.Containers[0]
			if got := envValuesNamed(ctr, TrackerURLEnv); !slices.Equal(got, tc.want) {
				t.Errorf("the daemon container carries %s = %q, want exactly %q", TrackerURLEnv, got, tc.want)
			}
		})
	}
}

// TestDaemonNoTrackerURLRefusedWithoutTheTracker holds the refusal of the switch
// with no tracker to read it: Build refuses it, and the error names both fields,
// so the caller can see which one to drop.
func TestDaemonNoTrackerURLRefusedWithoutTheTracker(t *testing.T) {
	t.Parallel()

	v := goldenValues(t)
	v.NoTrackerURL = true
	_, err := Build(v)
	if err == nil {
		t.Fatal("Build accepted Values.NoTrackerURL without Values.Tracker")
	}
	for _, field := range []string{"Values.NoTrackerURL", "Values.Tracker"} {
		if !strings.Contains(err.Error(), field) {
			t.Errorf("Build refused the switch with %q, want the error to name %q", err, field)
		}
	}
}

// TestTrackerDaemonGolden holds the daemon Deployment's shape when the tracker
// is rendered: the pod's environment gains TRACKER_URL and nothing else moves.
// It is the daemon's golden; the tracker's own objects are walked by
// TestTrackerDeployment.
func TestTrackerDaemonGolden(t *testing.T) {
	t.Parallel()
	built := mustBuild(t, trackerValues(t))
	compareGolden(t, filepath.Join(packageDir(t), "testdata"), "deployment-tracker.yaml", document(t, built.Deployment))
}

// TestTrackerdDeploymentGolden holds the trackerd Deployment's rendered shape,
// its pod and its own resource pair, when the tracker is rendered. The daemon's
// golden does not cover it: TestTrackerDeployment walks the fields by hand.
func TestTrackerdDeploymentGolden(t *testing.T) {
	t.Parallel()
	built := mustBuild(t, trackerValues(t))
	compareGolden(t, filepath.Join(packageDir(t), "testdata"), "deployment-trackerd.yaml", document(t, built.TrackerDeployment))
}

// TestTrackerDeployment walks the tracker pod: trackerd on loopback with the DSN
// Secret's dsn key in TRACKER_DSN, the relay sidecar publishing TrackerPort from
// TrackerListenPort, and the pod shape that reaches nothing else: no
// ServiceAccount token, no volume, a surge roll with no unavailable pod, its own small
// resource pair.
func TestTrackerDeployment(t *testing.T) {
	t.Parallel()
	v := trackerValues(t)
	dep := mustBuild(t, v).TrackerDeployment
	if dep.Kind != "Deployment" || dep.Metadata.Name != TrackerName || dep.Metadata.Namespace != DefaultNamespace {
		t.Fatalf("the tracker Deployment = %s %s/%s, want Deployment %s/%s", dep.Kind, dep.Metadata.Namespace, dep.Metadata.Name, DefaultNamespace, TrackerName)
	}
	if dep.Spec.Replicas != 1 || dep.Spec.Strategy.Type != "RollingUpdate" {
		t.Errorf("the tracker Deployment runs %d replicas under %q, want 1 under RollingUpdate", dep.Spec.Replicas, dep.Spec.Strategy.Type)
	}
	ru := dep.Spec.Strategy.RollingUpdate
	if ru == nil || ru.MaxUnavailable == nil || ru.MaxSurge == nil {
		t.Fatalf("the tracker strategy is %+v, want RollingUpdate with maxUnavailable and maxSurge set", dep.Spec.Strategy)
	}
	if *ru.MaxUnavailable != 0 || *ru.MaxSurge != 1 {
		t.Errorf("the tracker rolls with maxUnavailable %d and maxSurge %d, want 0 and 1", *ru.MaxUnavailable, *ru.MaxSurge)
	}
	pod := dep.Spec.Template.Spec
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Errorf("the tracker pod sets automountServiceAccountToken to %v, want false", pod.AutomountServiceAccountToken)
	}
	if len(pod.Containers) != 1 || len(pod.InitContainers) != 1 {
		t.Fatalf("the tracker pod has %d containers and %d init containers, want trackerd and the relay sidecar alone", len(pod.Containers), len(pod.InitContainers))
	}

	ctr := pod.Containers[0]
	if ctr.Name != TrackerName || ctr.Image != v.Image {
		t.Errorf("the trackerd container = %s on %s, want %s on the daemon image %s", ctr.Name, ctr.Image, TrackerName, v.Image)
	}
	if !slices.Equal(ctr.Command, []string{"trackerd"}) {
		t.Errorf("the trackerd command = %q, want [trackerd]", ctr.Command)
	}
	if want := []string{"-listen", fmt.Sprintf("127.0.0.1:%d", TrackerListenPort)}; !slices.Equal(ctr.Args, want) {
		t.Errorf("the trackerd args = %q, want %q: trackerd refuses a non-loopback listen", ctr.Args, want)
	}
	if ctr.Resources == nil || !maps.Equal(ctr.Resources.Requests, trackerResourceRequests()) || !maps.Equal(ctr.Resources.Limits, trackerResourceLimits()) {
		t.Errorf("the trackerd resources = %+v, want requests %v and limits %v", ctr.Resources, trackerResourceRequests(), trackerResourceLimits())
	}
	var dsn *EnvVar
	for i := range ctr.Env {
		if ctr.Env[i].Name == TrackerDSNEnv {
			dsn = &ctr.Env[i]
		}
	}
	if dsn == nil || dsn.ValueFrom == nil || dsn.ValueFrom.SecretKeyRef == nil {
		t.Fatalf("the trackerd %s entry = %+v, want a secretKeyRef", TrackerDSNEnv, dsn)
	}
	if sel := dsn.ValueFrom.SecretKeyRef; sel.Name != v.TrackerDSNSecret || sel.Key != TrackerDSNKey {
		t.Errorf("the %s secretKeyRef = %s/%s, want %s/%s", TrackerDSNEnv, sel.Name, sel.Key, v.TrackerDSNSecret, TrackerDSNKey)
	}
	// A Secret reference renders as valueFrom alone: Kubernetes refuses an entry
	// that carries both value and valueFrom.
	if got := string(document(t, ctr.Env)); strings.Contains(got, "value:") {
		t.Errorf("the trackerd environment renders a literal value beside the Secret reference:\n%s", got)
	}

	relay := pod.InitContainers[0]
	if relay.Name != TrackerRelayContainer || relay.Image != v.ProxyImage {
		t.Errorf("the relay = %s on %s, want %s on the proxy image %s", relay.Name, relay.Image, TrackerRelayContainer, v.ProxyImage)
	}
	if want := []string{
		fmt.Sprintf("TCP-LISTEN:%d,fork,reuseaddr", TrackerPort),
		fmt.Sprintf("TCP:127.0.0.1:%d", TrackerListenPort),
	}; !slices.Equal(relay.Args, want) {
		t.Errorf("the relay args = %q, want %q: it listens on every interface and forwards to trackerd's loopback port", relay.Args, want)
	}
	if relay.RestartPolicy != "Always" {
		t.Errorf("the relay restartPolicy = %q, want Always, so the kubelet stops it after trackerd exits", relay.RestartPolicy)
	}
	if relay.Resources == nil || !maps.Equal(relay.Resources.Requests, proxyResourceList(proxyCPU)) || !maps.Equal(relay.Resources.Limits, proxyResourceList(proxyCPU)) {
		t.Errorf("the relay resources = %+v, want requests and limits equal to %v", relay.Resources, proxyResourceList(proxyCPU))
	}

	labels := dep.Spec.Template.Metadata.Labels
	for k, want := range dep.Spec.Selector.MatchLabels {
		if labels[k] != want {
			t.Errorf("the Deployment selects %s=%s, which the tracker pod (%v) does not carry", k, want, labels)
		}
	}
	for k, want := range mustBuild(t, goldenValues(t)).Deployment.Spec.Selector.MatchLabels {
		if labels[k] == want {
			t.Errorf("the tracker pod carries the daemon's selector %s=%s", k, want)
		}
	}
}

// TestTrackerdResourcesIndependentOfDaemon holds trackerd to the pair of its own
// at the render flags that starved the tier sweep (gt-pau2nv): with --cpu 3
// --memory 6Gi the tracker pod must not ask for the daemon's share.
func TestTrackerdResourcesIndependentOfDaemon(t *testing.T) {
	t.Parallel()
	v := trackerValues(t)
	v.CPU = "3"
	v.Memory = "6Gi"
	m := mustBuild(t, v)

	ctr := m.TrackerDeployment.Spec.Template.Spec.Containers[0]
	if ctr.Resources == nil {
		t.Fatalf("the trackerd container carries no resources, want requests %v and limits %v", trackerResourceRequests(), trackerResourceLimits())
	}
	if got, want := ctr.Resources.Requests, trackerResourceRequests(); !maps.Equal(got, want) {
		t.Errorf("the trackerd requests = %v, want %v", got, want)
	}
	if got, want := ctr.Resources.Limits, trackerResourceLimits(); !maps.Equal(got, want) {
		t.Errorf("the trackerd limits = %v, want %v", got, want)
	}
	// The failure the bead names: trackerd carrying the daemon's share at the
	// render flags that starved the sweep.
	if maps.Equal(ctr.Resources.Requests, resourceList(v)) || maps.Equal(ctr.Resources.Limits, resourceList(v)) {
		t.Errorf("the trackerd resources = %+v ask for the daemon's %v: --cpu and --memory size the daemon, not trackerd", ctr.Resources, resourceList(v))
	}
}

// TestDaemonAndDashboardResourcesIgnoreTheTracker: turning the tracker on leaves
// the other Deployments' shares as they were. The daemon keeps Values.CPU and
// Values.Memory, and the dashboard carries none.
func TestDaemonAndDashboardResourcesIgnoreTheTracker(t *testing.T) {
	t.Parallel()
	v := dashboardValues(t)
	v.Tracker = true
	v.TrackerDSNSecret = "town-tracker-dsn"
	v.CPU = "3"
	v.Memory = "6Gi"
	m := mustBuild(t, v)

	daemon := m.Deployment.Spec.Template.Spec.Containers[0]
	if daemon.Resources == nil || !maps.Equal(daemon.Resources.Requests, resourceList(v)) || !maps.Equal(daemon.Resources.Limits, resourceList(v)) {
		t.Errorf("the daemon resources = %+v, want requests and limits %v from --cpu and --memory", daemon.Resources, resourceList(v))
	}
	if dashboard := m.DashboardDeployment.Spec.Template.Spec.Containers[0].Resources; dashboard != nil {
		t.Errorf("the dashboard resources = %+v, want the none it carried before", dashboard)
	}
}

// TestTrackerService walks the Service that publishes the relay: ClusterIP on
// TrackerPort named http, selecting the tracker pod by its own label and no
// other pod, and absent from a render with Values.Tracker unset.
func TestTrackerService(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, trackerValues(t))
	svc := m.TrackerService
	if svc.Kind != "Service" || svc.Metadata.Name != TrackerName || svc.Metadata.Namespace != DefaultNamespace {
		t.Fatalf("the tracker Service = %s %s/%s, want Service %s/%s", svc.Kind, svc.Metadata.Namespace, svc.Metadata.Name, DefaultNamespace, TrackerName)
	}
	if svc.Spec.Type != "ClusterIP" || svc.Spec.ExternalName != "" {
		t.Errorf("the tracker Service = type %q externalName %q, want a ClusterIP Service with no external name", svc.Spec.Type, svc.Spec.ExternalName)
	}
	if want := trackerLabels(); !maps.Equal(svc.Metadata.Labels, want) {
		t.Errorf("the tracker Service labels = %v, want %v", svc.Metadata.Labels, want)
	}
	if len(svc.Spec.Ports) != 1 {
		t.Fatalf("the tracker Service publishes %+v, want the relay port alone", svc.Spec.Ports)
	}
	if got := svc.Spec.Ports[0]; got.Name != "http" || got.Port != TrackerPort || got.Protocol != "TCP" {
		t.Errorf("the tracker Service publishes %+v, want http on %d/TCP", got, TrackerPort)
	}
	if want := trackerSelectorLabels(); !maps.Equal(svc.Spec.Selector, want) {
		t.Errorf("the tracker Service selects %v, want %v", svc.Spec.Selector, want)
	}
	pod := m.TrackerDeployment.Spec.Template.Metadata.Labels
	for k, want := range svc.Spec.Selector {
		if pod[k] != want {
			t.Errorf("the Service selects %s=%s, which the tracker pod (%v) does not carry", k, want, pod)
		}
	}
	// The daemon's and dashboard's pods must not carry the tracker's selector, or
	// its Service would publish them too.
	daemonPod := m.Deployment.Spec.Template.Metadata.Labels
	for k, want := range svc.Spec.Selector {
		if daemonPod[k] == want {
			t.Errorf("the daemon pod carries the tracker Service's selector %s=%s", k, want)
		}
	}
	dashboardPod := mustBuild(t, dashboardValues(t)).DashboardDeployment.Spec.Template.Metadata.Labels
	for k, want := range svc.Spec.Selector {
		if dashboardPod[k] == want {
			t.Errorf("the dashboard pod carries the tracker Service's selector %s=%s", k, want)
		}
	}

	if got := mustBuild(t, goldenValues(t)).TrackerService; got.Kind != "" {
		t.Errorf("Values.Tracker is unset but the tracker Service renders as %s %s", got.Kind, got.Metadata.Name)
	}
}

// TestTrackerProbes holds both probes to an exec of curl through the relay on
// TrackerPort, with no -f: trackerd answers an unauthenticated request with a
// 401, and any HTTP answer proves it responded. A probe on trackerd's loopback
// port, or one carrying -f, is the failure this test names. The liveness numbers
// are at least the readiness numbers, as for the dashboard.
func TestTrackerProbes(t *testing.T) {
	t.Parallel()
	ctr := mustBuild(t, trackerValues(t)).TrackerDeployment.Spec.Template.Spec.Containers[0]
	readiness, liveness := ctr.ReadinessProbe, ctr.LivenessProbe
	if readiness == nil || liveness == nil {
		t.Fatalf("the tracker probes = %+v and %+v, want both set", readiness, liveness)
	}
	want := []string{
		"curl", "-sS", "-o", "/dev/null", "--max-time", "5",
		fmt.Sprintf("http://127.0.0.1:%d/v1/stats", TrackerPort),
	}
	for _, tc := range []struct {
		name                               string
		probe                              *Probe
		initial, period, timeout, failures int32
	}{
		{"readiness", readiness, 20, 15, 10, 3},
		{"liveness", liveness, 60, 60, 15, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.probe.Exec == nil {
				t.Fatalf("the %s probe has no exec, want %q", tc.name, want)
			}
			if got := tc.probe.Exec.Command; !slices.Equal(got, want) {
				t.Errorf("the %s probe runs %q, want %q: the URL is the relay's port, which trackerd answers through", tc.name, got, want)
			}
			// A combined short flag such as -fsS turns -f on too, and -f fails
			// curl on trackerd's 401, keeping the pod not Ready for ever.
			for _, arg := range tc.probe.Exec.Command {
				if arg == "-f" || arg == "--fail" || (strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "f")) {
					t.Errorf("the %s probe passes %q, which fails curl on the 401 trackerd sends an unauthenticated request", tc.name, arg)
				}
			}
			if tc.probe.InitialDelaySeconds != tc.initial || tc.probe.PeriodSeconds != tc.period ||
				tc.probe.TimeoutSeconds != tc.timeout || tc.probe.FailureThreshold != tc.failures {
				t.Errorf("the %s numbers = initial %d, period %d, timeout %d, failure %d, want %d, %d, %d, %d",
					tc.name, tc.probe.InitialDelaySeconds, tc.probe.PeriodSeconds, tc.probe.TimeoutSeconds, tc.probe.FailureThreshold,
					tc.initial, tc.period, tc.timeout, tc.failures)
			}
			doc := string(document(t, tc.probe))
			if !strings.Contains(doc, "exec:") {
				t.Errorf("the %s probe renders as\n%s\nwant an exec action", tc.name, doc)
			}
			// A tcpSocket passes while trackerd is down: the relay accepts the
			// connection before it opens the forward to trackerd's loopback port.
			if strings.Contains(doc, "tcpSocket:") {
				t.Errorf("the %s probe renders a tcpSocket, which the relay answers with trackerd down:\n%s", tc.name, doc)
			}
		})
	}
	if liveness.InitialDelaySeconds < readiness.InitialDelaySeconds || liveness.PeriodSeconds < readiness.PeriodSeconds ||
		liveness.TimeoutSeconds < readiness.TimeoutSeconds || liveness.FailureThreshold < readiness.FailureThreshold {
		t.Errorf("liveness %+v is stricter than readiness %+v", *liveness, *readiness)
	}
}

// TestTrackerPodHasNoHostPath holds the tracker pod to no volume at all: it
// mounts nothing of the Mac and nothing of the town, so no hostPath under
// /Users can reach it.
func TestTrackerPodHasNoHostPath(t *testing.T) {
	t.Parallel()
	pod := mustBuild(t, trackerValues(t)).TrackerDeployment.Spec.Template.Spec
	if len(pod.Volumes) != 0 {
		t.Errorf("the tracker pod mounts %d volumes (%+v), want none", len(pod.Volumes), pod.Volumes)
	}
	for _, vol := range pod.Volumes {
		if vol.HostPath == nil {
			continue
		}
		t.Errorf("the tracker pod has hostPath %s at %s", vol.HostPath.Path, vol.Name)
	}
}

// TestTrackerRefusals drives each refusal the tracker values have: no relay
// image, no DSN Secret, a DSN Secret that is not a Secret name, a rehearsal, and
// a DSN Secret with no tracker to read it. Each names the value at fault.
func TestTrackerRefusals(t *testing.T) {
	t.Parallel()
	noRelay := trackerValues(t)
	noRelay.ProxyImage = ""
	noDSN := trackerValues(t)
	noDSN.TrackerDSNSecret = ""
	dsnNotAName := trackerValues(t)
	dsnNotAName.TrackerDSNSecret = "postgres://tracker@db.example/town"
	rehearsal := rehearsalValues(t)
	rehearsal.Tracker = true
	rehearsal.TrackerDSNSecret = "town-tracker-dsn"
	orphan := goldenValues(t)
	orphan.TrackerDSNSecret = "town-tracker-dsn"
	for _, tc := range []struct {
		name string
		v    Values
		want string
	}{
		{"no relay image", noRelay, "Values.ProxyImage"},
		{"no DSN Secret", noDSN, "Values.TrackerDSNSecret"},
		{"a DSN Secret that is not a name", dsnNotAName, "Values.TrackerDSNSecret"},
		{"a rehearsal", rehearsal, "Values.Rehearsal"},
		{"a DSN Secret without the tracker", orphan, "Values.Tracker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Build(tc.v)
			if err == nil {
				t.Fatalf("Build accepted %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Build refused %s with %q, want the error to name %q", tc.name, err, tc.want)
			}
		})
	}
}

// TestTrackerAbsentFromTheGoldenValues holds that a render without Values.Tracker
// writes no tracker object: the daemon is the only Deployment, and no document
// carries an empty kind, which is how an unrendered object would leak.
func TestTrackerAbsentFromTheGoldenValues(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues(t))
	if m.TrackerDeployment.Kind != "" {
		t.Errorf("Values.Tracker is unset but the render carries a %s %s", m.TrackerDeployment.Kind, m.TrackerDeployment.Metadata.Name)
	}
	if m.TrackerService.Kind != "" {
		t.Errorf("Values.Tracker is unset but the render carries a %s %s", m.TrackerService.Kind, m.TrackerService.Metadata.Name)
	}
	var buf bytes.Buffer
	if err := Render(&buf, m); err != nil {
		t.Fatalf("Render: %v", err)
	}
	dec := yaml.NewDecoder(&buf)
	for {
		var doc struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
		}
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decoding the rendered stream: %v", err)
		}
		if doc.Kind == "" {
			t.Errorf("the render writes a document with no kind (%+v), which is how an unrendered object leaks", doc)
		}
		if doc.Kind == "Deployment" && doc.Metadata.Name != Name {
			t.Errorf("Values.Tracker is unset but the render carries Deployment %q", doc.Metadata.Name)
		}
		if doc.Kind == "Service" && doc.Metadata.Name == TrackerName {
			t.Errorf("Values.Tracker is unset but the render carries Service %q", doc.Metadata.Name)
		}
	}
}

func TestRenderRefusesBadValues(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(*Values)
		field  string
		// reason is text the refusal must carry beyond the field's name, for a
		// row whose value a later grammar check would refuse anyway.
		reason string
	}{
		{"a malformed town-state size", func(v *Values) { v.TownStateStorage = "20GB" }, "Values.TownStateStorage", ""},
		{"a zero town-state size", func(v *Values) { v.TownStateStorage = "0Gi" }, "Values.TownStateStorage", ""},
		{"a malformed landing size", func(v *Values) { v.LandingWorkStorage = "twenty" }, "Values.LandingWorkStorage", ""},
		{"a zero landing size", func(v *Values) { v.LandingWorkStorage = "0Ti" }, "Values.LandingWorkStorage", ""},
		{"a malformed dolt-backup size", func(v *Values) { v.DoltBackupStorage = "20GB" }, "Values.DoltBackupStorage", ""},
		{"a zero dolt-backup size", func(v *Values) { v.DoltBackupStorage = "0Gi" }, "Values.DoltBackupStorage", ""},
		{"a loopback host gateway address", func(v *Values) { v.HostGatewayIP = "127.0.0.1" }, "Values.HostGatewayIP", "loopback"},
		{"an unspecified host gateway address", func(v *Values) { v.HostGatewayIP = "0.0.0.0" }, "Values.HostGatewayIP", "unspecified"},
		{"an IPv6 host gateway address", func(v *Values) { v.HostGatewayIP = "fd00::1" }, "Values.HostGatewayIP", ""},
		{"a host gateway that is not an address", func(v *Values) { v.HostGatewayIP = "host.gateway.local" }, "Values.HostGatewayIP", ""},
		{"an empty Forgejo service", func(v *Values) { v.ForgejoService = "" }, "Values.ForgejoService", "is empty"},
		{"an empty Forgejo namespace", func(v *Values) { v.ForgejoNamespace = "" }, "Values.ForgejoNamespace", "is empty"},
		{"a malformed Forgejo service", func(v *Values) { v.ForgejoService = "Forgejo_Svc" }, "Values.ForgejoService", ""},
		{"a malformed Forgejo namespace", func(v *Values) { v.ForgejoNamespace = "ci.prod" }, "Values.ForgejoNamespace", ""},
		{"a Secret entry with no name", func(v *Values) { v.Secrets[0].Name = "" }, "Values.Secrets[0]", "has no name"},
		{"a Secret entry that is not a DNS subdomain", func(v *Values) { v.Secrets[0].Name = "a_b" }, "Values.Secrets[0]", "DNS-1123 subdomain"},
		{"a Secret entry that is a path", func(v *Values) { v.Secrets[0].Name = "forgejo/landing.env" }, "Values.Secrets[0]", ""},
		{"a Secret entry that is absolute", func(v *Values) { v.Secrets[0].Name = "/etc/passwd" }, "Values.Secrets[0]", ""},
		{"a Secret entry that is ..", func(v *Values) { v.Secrets[0].Name = ".." }, "Values.Secrets[0]", ""},
		{"a Secret entry whose mode is readable by others", func(v *Values) { v.Secrets[0].Mode = "0644" }, "Values.Secrets[0]", "no group or other bits"},
		{"a Secret entry whose mode is not octal", func(v *Values) { v.Secrets[0].Mode = "rw-------" }, "Values.Secrets[0]", "octal"},
		{"a Secret entry whose mode has three digits", func(v *Values) { v.Secrets[0].Mode = "600" }, "Values.Secrets[0]", "four-digit octal"},
		{"a Secret entry whose mode has a leading digit", func(v *Values) { v.Secrets[0].Mode = "1600" }, "Values.Secrets[0]", "four-digit octal"},
		{"a Secret entry with a control character", func(v *Values) { v.Secrets[0].Name = "a\tb" }, "Values.Secrets[0]", ""},
		{"a duplicate Secret entry", func(v *Values) { v.Secrets[1].Name = v.Secrets[0].Name }, "Values.Secrets[1]", ""},
		{"no Secret entries", func(v *Values) { v.Secrets = nil }, "Values.Secrets", ""},
		{"a malformed namespace", func(v *Values) { v.Namespace = "GT" }, "Values.Namespace", ""},
		{"a malformed storage class", func(v *Values) { v.StorageClass = "local path" }, "Values.StorageClass", ""},
		{"an image by tag", func(v *Values) { v.Image = "registry.example.com/gt/gastown-daemon:v1" }, "Values.Image", ""},
		{"a missing single-owner acknowledgement", func(v *Values) { v.ConfirmContainerStopped = false }, "Values.ConfirmContainerStopped", "the Docker Desktop container owns the town until it is stopped"},
		{"an om token with no Secret", func(v *Values) { v.Secrets = withoutSecret(v.Secrets, OMTokenFile) }, "Values.OMToken", ""},
		{"a forge host with no Secret", func(v *Values) { v.Secrets = withoutSecret(v.Secrets, ForgeTokenFile) }, "Values.ForgeHost", ""},
		{"a forge host that is a URL", func(v *Values) { v.ForgeHost = "https://forgejo:3000" }, "Values.ForgeHost", ""},
		{"a forge port outside the range", func(v *Values) { v.ForgeHost = "forgejo:70000" }, "Values.ForgeHost", ""},
		{"no CPU share", func(v *Values) { v.CPU = "" }, "Values.CPU", "no source gives the daemon's measured CPU share"},
		{"a malformed CPU share", func(v *Values) { v.CPU = "two" }, "Values.CPU", ""},
		{"a zero CPU share", func(v *Values) { v.CPU = "0m" }, "Values.CPU", ""},
		{"no memory share", func(v *Values) { v.Memory = "" }, "Values.Memory", "no source gives the daemon's measured memory share"},
		{"a memory share with no suffix", func(v *Values) { v.Memory = "4096" }, "Values.Memory", ""},
		{"a grace period under the drain bound", func(v *Values) { v.TerminationGraceSeconds = MinimumTerminationGraceSeconds - 1 }, "Values.TerminationGraceSeconds", ""},
		{"an env key that is not a variable name", func(v *Values) { v.Env["A-B"] = "x" }, `Values.Env["A-B"]`, ""},
		{"an env key the render sets itself", func(v *Values) { v.Env[TownRootEnv] = "/elsewhere" }, `Values.Env["GT_TOWN_ROOT"]`, ""},
		{"an env key the pod sets itself", func(v *Values) { v.Env[timeZoneEnv] = "Europe/Berlin" }, `Values.Env["TZ"]`, ""},
		{"an env key the pod drops", func(v *Values) { v.Env[cloudReportsEnv] = "/Users/Shared/gt-cloud/reports" }, `Values.Env["GT_CLOUD_REPORTS_DIR"]`, "drops"},
		{"an env name with no decision", func(v *Values) { v.Env["SOME_UNDECIDED"] = "x" }, `Values.Env["SOME_UNDECIDED"]`, "no decision"},
		{"the forge API root with a forge host", func(v *Values) { v.Env[forgejoAPIURLEnv] = "http://elsewhere:3000/api/v1" }, `Values.Env["FORGEJO_API_URL"]`, "from Values.ForgeHost when one is given"},
		{"the forge API root with no forge host", func(v *Values) { v.ForgeHost = ""; v.Env[forgejoAPIURLEnv] = "http://elsewhere:3000/api/v1" }, `Values.Env["FORGEJO_API_URL"]`, "from Values.ForgeHost when one is given"},
		{"the tracker URL with the tracker on", func(v *Values) {
			v.Tracker = true
			v.TrackerDSNSecret = "town-tracker-dsn"
			v.Env[TrackerURLEnv] = "http://elsewhere:7433"
		}, `Values.Env["TRACKER_URL"]`, "from Values.Tracker"},
		{"the tracker URL with the tracker off", func(v *Values) { v.Env[TrackerURLEnv] = "http://elsewhere:7433" }, `Values.Env["TRACKER_URL"]`, "from Values.Tracker"},
		{"the story-points embedder endpoint", func(v *Values) { v.Env[storypointsEmbedURLEnv] = "http://elsewhere:11434" }, `Values.Env["STORYPOINTS_EMBED_URL"]`, "sets this variable itself"},
		{"a Dolt host the alias does not map", func(v *Values) { v.Env[doltServerHostEnv] = "localhost" }, `Values.Env["BEADS_DOLT_SERVER_HOST"]`, ""},
		{"a backup root away from the claim", func(v *Values) { v.Env[doltBackupRootEnv] = "/elsewhere/dolt" }, `Values.Env["GT_DOLT_BACKUP_ROOT"]`, ""},
		{"an env value that looks like a secret", func(v *Values) { v.Env[awsRegionEnv] = "ghp_0123456789abcdefghijklmnopqrstuvwxyz" }, `Values.Env["AWS_REGION"]`, ""},
		{"two Secret files whose volume names collide", func(v *Values) {
			v.Secrets = append(v.Secrets, templates.SecretFile{Name: "x.y"}, templates.SecretFile{Name: "x-y"})
		}, "Values.Secrets", ""},
		{"a Secret file whose volume name is too long", func(v *Values) {
			// Each label of the Secret name fits 63 characters, but the volume
			// name joins them, so only the volume-name check refuses it.
			v.Secrets = append(v.Secrets, templates.SecretFile{
				Name: strings.Repeat("a", 30) + "." + strings.Repeat("b", 30),
			})
		}, "Values.Secrets", "longer than 63 characters"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := goldenValues(t)
			tc.change(&v)
			_, err := Build(v)
			if err == nil {
				t.Fatalf("Build = a render, want a refusal naming %s", tc.field)
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Errorf("Build refused with %q, want %s named", err, tc.field)
			}
			if tc.reason != "" && !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("Build refused with %q, want the reason %q", err, tc.reason)
			}
		})
	}
}

// TestAnEmptyTargetTakesTheDefaultPair holds the default the package supplies: a
// caller that names no Forgejo Service renders the default pair.
func TestAnEmptyTargetTakesTheDefaultPair(t *testing.T) {
	t.Parallel()
	v := goldenValues(t)
	v.ForgejoService, v.ForgejoNamespace = "", ""
	m := mustBuild(t, v)
	want := DefaultForgejoService + "." + DefaultForgejoNamespace + ".svc.cluster.local"
	if got := m.ForgejoService.Spec.ExternalName; got != want {
		t.Errorf("the Service resolves to %q, want the default pair %q", got, want)
	}
}

// TestDoltBackupClaim holds the claim that carries the host's Dolt backups: it
// exists at the default size on the claims' class, and the pod mounts it at the
// path the compose file mounts read-write, while a rehearsal mounts it read-only
// so it can never write a backup of the live Dolt.
func TestDoltBackupClaim(t *testing.T) {
	t.Parallel()

	m := mustBuild(t, goldenValues(t))
	claim := m.DoltBackupClaim
	if claim.Metadata.Name != DoltBackupClaim || claim.Metadata.Namespace != DefaultNamespace {
		t.Errorf("the claim is %s/%s, want %s/%s", claim.Metadata.Namespace, claim.Metadata.Name, DefaultNamespace, DoltBackupClaim)
	}
	if got := claim.Spec.Resources.Requests["storage"]; got != DefaultDoltBackupStorage {
		t.Errorf("the %s claim's size = %q, want the default %q", DoltBackupClaim, got, DefaultDoltBackupStorage)
	}
	if got := claim.Spec.StorageClassName; got != DefaultStorageClass {
		t.Errorf("the %s claim's class = %q, want %q", DoltBackupClaim, got, DefaultStorageClass)
	}

	v := goldenValues(t)
	v.DoltBackupStorage = "40Gi"
	if got := mustBuild(t, v).DoltBackupClaim.Spec.Resources.Requests["storage"]; got != "40Gi" {
		t.Errorf("a caller's 40Gi rendered as %q, want the caller's size", got)
	}

	for _, tc := range []struct {
		name string
		v    Values
		// wantRO is what the mount at DoltBackupPath must carry.
		wantRO bool
	}{
		{"the live pod", goldenValues(t), false},
		{"a rehearsal", rehearsalValues(t), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := mustBuild(t, tc.v).Deployment.Spec.Template.Spec
			mount := volumeMountAt(pod.Containers[0].VolumeMounts, DoltBackupPath)
			if mount == nil {
				t.Fatalf("the pod mounts nothing at %s", DoltBackupPath)
			}
			if mount.Name != DoltBackupClaim {
				t.Errorf("the mount at %s carries the volume %q, want %q", DoltBackupPath, mount.Name, DoltBackupClaim)
			}
			if mount.ReadOnly != tc.wantRO {
				t.Errorf("the %s mount's readOnly = %t, want %t", DoltBackupClaim, mount.ReadOnly, tc.wantRO)
			}
			if got := volumeClaim(pod.Volumes, mount.Name); got != DoltBackupClaim {
				t.Errorf("the volume %q carries the claim %q, want %q", mount.Name, got, DoltBackupClaim)
			}
		})
	}
}

// TestDoltBackupHostPathReplacesTheClaim holds the live pod to the host's Dolt
// backup directory. With DoltBackupHostPath set, the pod mounts that directory
// read-write at DoltBackupPath and the render writes no dolt-backup claim; with
// it empty, the claim carries the backups as before (gt-cbsx3k).
func TestDoltBackupHostPathReplacesTheClaim(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		hostPath string
	}{
		{"the claim", ""},
		{"the host path", DoltBackupPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := goldenValues(t)
			v.DoltBackupHostPath = tc.hostPath
			m := mustBuild(t, v)

			// The claim is rendered only without a host path: a nil claim is
			// the one Render skips.
			if tc.hostPath == "" && (m.DoltBackupClaim == nil || m.DoltBackupClaim.Kind != "PersistentVolumeClaim") {
				t.Errorf("the render carries no %s claim, want one without a host path", DoltBackupClaim)
			}
			if tc.hostPath != "" && m.DoltBackupClaim != nil {
				t.Errorf("the render carries the %s claim %q, want none with a host path", DoltBackupClaim, m.DoltBackupClaim.Metadata.Name)
			}
			var out bytes.Buffer
			if err := Render(&out, m); err != nil {
				t.Fatalf("Render: %v", err)
			}
			claims := strings.Count(out.String(), "kind: PersistentVolumeClaim")
			wantClaims := 3
			if tc.hostPath != "" {
				wantClaims = 2
			}
			if claims != wantClaims {
				t.Errorf("Render wrote %d PersistentVolumeClaims, want %d", claims, wantClaims)
			}

			pod := m.Deployment.Spec.Template.Spec
			mount := volumeMountAt(pod.Containers[0].VolumeMounts, DoltBackupPath)
			if mount == nil {
				t.Fatalf("the pod mounts nothing at %s", DoltBackupPath)
			}
			if mount.Name != DoltBackupClaim || mount.ReadOnly {
				t.Errorf("the mount at %s is volume %q readOnly %t, want %q read-write", DoltBackupPath, mount.Name, mount.ReadOnly, DoltBackupClaim)
			}
			vol := volumeNamed(pod.Volumes, mount.Name)
			if vol == nil {
				t.Fatalf("the pod has no volume %q", mount.Name)
			}
			if tc.hostPath == "" {
				if vol.HostPath != nil || volumeClaim(pod.Volumes, DoltBackupClaim) != DoltBackupClaim {
					t.Errorf("the %s volume = %+v, want the %s claim and no host path", DoltBackupClaim, vol, DoltBackupClaim)
				}
				return
			}
			if vol.PersistentVolumeClaim != nil {
				t.Errorf("the %s volume still carries a claim %q, want the host path alone", DoltBackupClaim, vol.PersistentVolumeClaim.ClaimName)
			}
			if vol.HostPath == nil || vol.HostPath.Path != tc.hostPath || vol.HostPath.Type != "Directory" {
				t.Errorf("the %s volume = %+v, want a Directory host path %s", DoltBackupClaim, vol.HostPath, tc.hostPath)
			}
		})
	}
}

// TestRenderWritesTheDoltBackupClaimWhateverItsTypeMeta holds the render's choice
// to whether Build set the claim, not to a field the claim may leave zero: a
// claim with no TypeMeta is still written, so one document carries its name
// (gt-1i5hjv).
func TestRenderWritesTheDoltBackupClaimWhateverItsTypeMeta(t *testing.T) {
	t.Parallel()

	m := mustBuild(t, goldenValues(t))
	m.DoltBackupClaim.TypeMeta = TypeMeta{}
	var out bytes.Buffer
	if err := Render(&out, m); err != nil {
		t.Fatalf("Render: %v", err)
	}

	written := 0
	dec := yaml.NewDecoder(&out)
	for {
		var doc struct {
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
		}
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("decoding the rendered stream: %v", err)
		}
		if doc.Metadata.Name == DoltBackupClaim {
			written++
		}
	}
	if written != 1 {
		t.Errorf("Render wrote %d documents named %s, want 1 for a claim with no TypeMeta", written, DoltBackupClaim)
	}
}

// TestDoltBackupRootIsAlwaysSetOnTheLivePod holds GT_DOLT_BACKUP_ROOT to the
// path the pod mounts the backups at, in every live render: with the claim or
// the host path, and whether or not the caller's environment names it. An unset
// root makes the daemon fall back to /root/gt-backups/dolt, which the pod does
// not have, so the town reads backup=none (gt-cbsx3k).
func TestDoltBackupRootIsAlwaysSetOnTheLivePod(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(*Values)
	}{
		{"the claim, env unset", func(*Values) {}},
		{"the host path, env unset", func(v *Values) { v.DoltBackupHostPath = DoltBackupPath }},
		{"the claim, env named", func(v *Values) { v.Env = liveEnv() }},
		{"the host path, env named", func(v *Values) {
			v.Env = liveEnv()
			v.DoltBackupHostPath = DoltBackupPath
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := goldenValues(t)
			tc.change(&v)
			pod := mustBuild(t, v).Deployment.Spec.Template.Spec.Containers[0]
			if got := envValuesNamed(pod, doltBackupRootEnv); !slices.Equal(got, []string{DoltBackupPath}) {
				t.Errorf("%s = %q, want exactly one value %q", doltBackupRootEnv, got, DoltBackupPath)
			}
		})
	}
}

// TestDoltBackupHostPathRefusesTheWrongMount holds the two host paths the render
// cannot use: a rehearsal, whose claim is read-only and owns no live backups, and
// a directory other than the one the Dolt container writes its backups to.
func TestDoltBackupHostPathRefusesTheWrongMount(t *testing.T) {
	t.Parallel()

	rehearsal := rehearsalValues(t)
	rehearsal.DoltBackupHostPath = DoltBackupPath
	elsewhere := goldenValues(t)
	elsewhere.DoltBackupHostPath = "/Users/sloan/elsewhere"

	for _, tc := range []struct {
		name string
		v    Values
	}{
		{"a rehearsal", rehearsal},
		{"another directory", elsewhere},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Build(tc.v)
			if err == nil || !strings.Contains(err.Error(), "Values.DoltBackupHostPath") {
				t.Errorf("Build = %v, want a refusal naming Values.DoltBackupHostPath", err)
			}
		})
	}
}

// TestHostGatewayAlias holds the pod's route to the host's Dolt server: a
// gateway IPv4 address renders one hostAlias for DoltHostName, every address
// that names no other machine is refused with the value named, and an empty
// value renders no alias with a comment on the Deployment saying so.
func TestHostGatewayAlias(t *testing.T) {
	t.Parallel()

	v := goldenValues(t)
	v.HostGatewayIP = "10.0.5.7"
	pod := mustBuild(t, v).Deployment.Spec.Template.Spec
	if len(pod.HostAliases) != 1 {
		t.Fatalf("the pod carries %d hostAliases, want one", len(pod.HostAliases))
	}
	if got := pod.HostAliases[0]; got.IP != "10.0.5.7" || !slices.Equal(got.Hostnames, []string{DoltHostName}) {
		t.Errorf("the hostAlias = %+v, want 10.0.5.7 -> %s", got, DoltHostName)
	}

	for _, refused := range []string{
		"127.0.0.1", "127.10.0.1", // loopback
		"0.0.0.0",        // unspecified
		"::1", "fd00::1", // IPv6
		"host.gateway.local", "10.0.5", "10.0.5.256", // not an address
	} {
		v := goldenValues(t)
		v.HostGatewayIP = refused
		_, err := Build(v)
		if err == nil {
			t.Errorf("Build with HostGatewayIP %q = a render, want a refusal naming the value", refused)
			continue
		}
		if !strings.Contains(err.Error(), "Values.HostGatewayIP") || !strings.Contains(err.Error(), refused) {
			t.Errorf("Build refused with %q, want Values.HostGatewayIP and the value %q named", err, refused)
		}
	}

	v = goldenValues(t)
	v.HostGatewayIP = ""
	// The proxy relays need a host too, and TestProxySidecars holds that
	// refusal; this case is the alias alone.
	v.ProxyImage = ""
	m := mustBuild(t, v)
	rendered := document(t, m.Deployment)
	var parsed struct {
		Spec struct {
			Template struct {
				Spec struct {
					HostAliases []HostAlias `yaml:"hostAliases"`
				} `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(rendered, &parsed); err != nil {
		t.Fatalf("parsing the rendered Deployment: %v", err)
	}
	if aliases := parsed.Spec.Template.Spec.HostAliases; len(aliases) != 0 {
		t.Errorf("the pod's rendered hostAliases = %+v with no gateway address, want none", aliases)
	}
	if !bytes.Contains(rendered, []byte("# "+noHostAliasComment)) {
		t.Errorf("the Deployment carries no comment saying it has no hostAlias:\n%s", rendered)
	}
	// The comment reaches the stream an apply reads, not only a single document.
	var stream bytes.Buffer
	if err := Render(&stream, m); err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !bytes.Contains(stream.Bytes(), []byte("# "+noHostAliasComment)) {
		t.Errorf("the rendered stream carries no comment saying the pod has no hostAlias:\n%s", stream.Bytes())
	}

	// The comment is about the absence, so it is gone once the alias is there.
	v.HostGatewayIP = "10.0.5.7"
	if bytes.Contains(document(t, mustBuild(t, v).Deployment), []byte(noHostAliasComment)) {
		t.Error("the Deployment with a hostAlias still carries the no-alias comment")
	}
}

// TestProxySidecars holds the two relays a live pod carries in the compose
// override's place: registry-proxy and gateway-proxy listen on 127.0.0.1 of the
// pod's network namespace and forward to the host gateway, so the sandbox
// sling's localhost:5001 and localhost:28443 reach the host as they do under
// compose. It also holds the refusals: a tag, and a proxy image with no gateway
// address, since neither can render a relay that forwards.
func TestProxySidecars(t *testing.T) {
	t.Parallel()

	pod := mustBuild(t, goldenValues(t)).Deployment.Spec.Template.Spec
	host := goldenValues(t).HostGatewayIP
	if len(pod.Containers) != 1 || pod.Containers[0].Name != Name {
		t.Fatalf("the pod carries %d regular containers, want the daemon alone", len(pod.Containers))
	}
	if len(pod.InitContainers) != 2 {
		t.Fatalf("the pod carries %d native sidecars, want its two relays", len(pod.InitContainers))
	}
	byName := make(map[string]Container, len(pod.InitContainers))
	for _, c := range pod.InitContainers {
		byName[c.Name] = c
	}
	for _, tc := range []struct {
		name string
		port int
		cpu  string
	}{
		{RegistryProxyContainer, RegistryProxyPort, defaultRegistryProxyCPU},
		{GatewayProxyContainer, GatewayProxyPort, defaultGatewayProxyCPU},
	} {
		c, ok := byName[tc.name]
		if !ok {
			t.Fatalf("the pod carries no %s native sidecar", tc.name)
		}
		if c.RestartPolicy != "Always" {
			t.Errorf("%s restartPolicy = %q, want Always: a native sidecar outlives the daemon's drain", tc.name, c.RestartPolicy)
		}
		if c.Image != testProxyImage {
			t.Errorf("%s image = %q, want the proxy digest %q", tc.name, c.Image, testProxyImage)
		}
		wantArgs := []string{
			fmt.Sprintf("TCP-LISTEN:%d,fork,reuseaddr,bind=127.0.0.1", tc.port),
			fmt.Sprintf("TCP:%s:%d", host, tc.port),
		}
		if !slices.Equal(c.Args, wantArgs) {
			t.Errorf("%s args = %q, want %q", tc.name, c.Args, wantArgs)
		}
		if c.Resources == nil {
			t.Fatalf("%s carries no resources, want the fixed share", tc.name)
		}
		if want := (map[string]string{"cpu": tc.cpu, "memory": proxyMemory}); !maps.Equal(c.Resources.Requests, want) {
			t.Errorf("%s requests = %v, want the share %v", tc.name, c.Resources.Requests, want)
		}
		if !maps.Equal(c.Resources.Requests, c.Resources.Limits) {
			t.Errorf("%s requests %v and limits %v; requests equal limits", tc.name, c.Resources.Requests, c.Resources.Limits)
		}
		if len(c.Env) != 0 || len(c.VolumeMounts) != 0 {
			t.Errorf("%s carries env %v and mounts %v, want neither", tc.name, c.Env, c.VolumeMounts)
		}
	}

	// Without a proxy image the pod carries no relay, and the Deployment says
	// so rather than leaving a reader to assume one.
	v := goldenValues(t)
	v.ProxyImage = ""
	m := mustBuild(t, v)
	if got := len(m.Deployment.Spec.Template.Spec.Containers); got != 1 {
		t.Errorf("the pod carries %d containers with no ProxyImage, want the daemon alone", got)
	}
	if rendered := document(t, m.Deployment); !bytes.Contains(rendered, []byte("# "+noProxyComment)) {
		t.Errorf("the Deployment with no ProxyImage carries no comment saying the pod has no relay:\n%s", rendered)
	}

	// A tag names whatever the registry holds at pull time, so it is refused
	// with the value a caller can correct.
	for _, image := range []string{
		"registry.example.com/gt/socat:1.8.0.3",
		"registry.example.com/gt/socat@sha256:FEEDFACE",
	} {
		v := goldenValues(t)
		v.ProxyImage = image
		_, err := Build(v)
		if err == nil {
			t.Errorf("Build with ProxyImage %q = a render, want a refusal", image)
			continue
		}
		if !strings.Contains(err.Error(), "Values.ProxyImage") || !strings.Contains(err.Error(), image) {
			t.Errorf("Build refused with %q, want Values.ProxyImage and the value %q named", err, image)
		}
	}

	// A relay with no host to forward to would listen and never forward.
	v = goldenValues(t)
	v.HostGatewayIP = ""
	_, err := Build(v)
	if err == nil {
		t.Fatal("Build with ProxyImage set and no HostGatewayIP = a render, want a refusal")
	}
	if !strings.Contains(err.Error(), "Values.HostGatewayIP") {
		t.Errorf("Build refused with %q, want Values.HostGatewayIP named", err)
	}
}

// TestRelayCPUShares holds the daemon pod's two relay CPU shares: with the Values
// fields empty gateway-proxy asks and is limited to 250m and registry-proxy to
// 100m, a set field carries its own figure in requests and limits, and a value
// cpuRE does not read is refused naming the field, with or without a relay
// rendered (gt-j9kj8y).
func TestRelayCPUShares(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		setup func(*Values)
		want  map[string]string
	}{
		{"defaults", func(*Values) {}, map[string]string{
			GatewayProxyContainer: "250m", RegistryProxyContainer: "100m"}},
		{"set", func(v *Values) { v.GatewayProxyCPU, v.RegistryProxyCPU = "1", "500m" },
			map[string]string{GatewayProxyContainer: "1", RegistryProxyContainer: "500m"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := goldenValues(t)
			tc.setup(&v)
			byName := make(map[string]Container)
			for _, c := range mustBuild(t, v).Deployment.Spec.Template.Spec.InitContainers {
				byName[c.Name] = c
			}
			for name, cpu := range tc.want {
				c, ok := byName[name]
				if !ok || c.Resources == nil {
					t.Fatalf("the pod carries no %s relay with resources", name)
				}
				want := map[string]string{"cpu": cpu, "memory": proxyMemory}
				if !maps.Equal(c.Resources.Requests, want) || !maps.Equal(c.Resources.Limits, want) {
					t.Errorf("%s share = %v/%v, want %v in both requests and limits", name, c.Resources.Requests, c.Resources.Limits, want)
				}
			}
		})
	}

	for _, tc := range []struct {
		field string
		set   func(*Values)
	}{
		{"Values.GatewayProxyCPU", func(v *Values) { v.GatewayProxyCPU = "0.25" }},
		{"Values.RegistryProxyCPU", func(v *Values) { v.RegistryProxyCPU = "0.25" }},
	} {
		for _, noRelay := range []bool{false, true} {
			v := goldenValues(t)
			if noRelay {
				v.ProxyImage = ""
			}
			tc.set(&v)
			if _, err := Build(v); err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Errorf("Build with %s = 0.25 and noRelay=%v = %v, want a refusal naming the field", tc.field, noRelay, err)
			}
		}
	}
}

// TestProxySidecarsStopAfterTheDaemon holds the rendered pod's shutdown order in
// the YAML the cluster reads. The kubelet stops the regular containers at SIGTERM
// and a native sidecar (an init container with restartPolicy Always) only after
// they have exited, so the daemon is the only regular container and the two
// relays are the native sidecars. The daemon's SIGTERM drain then reaches the
// gateway while it runs (gt-d4jrdc).
func TestProxySidecarsStopAfterTheDaemon(t *testing.T) {
	t.Parallel()
	type container struct {
		Name          string `yaml:"name"`
		RestartPolicy string `yaml:"restartPolicy"`
	}
	var doc struct {
		Spec struct {
			Template struct {
				Spec struct {
					InitContainers []container `yaml:"initContainers"`
					Containers     []container `yaml:"containers"`
				} `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(document(t, mustBuild(t, goldenValues(t)).Deployment), &doc); err != nil {
		t.Fatalf("the rendered Deployment does not parse: %v", err)
	}
	regular := doc.Spec.Template.Spec.Containers
	if len(regular) != 1 || regular[0].Name != Name {
		t.Errorf("the rendered pod's regular containers = %+v, want the daemon alone: a relay there stops with the SIGTERM", regular)
	}
	sidecars := doc.Spec.Template.Spec.InitContainers
	want := []container{
		{Name: RegistryProxyContainer, RestartPolicy: "Always"},
		{Name: GatewayProxyContainer, RestartPolicy: "Always"},
	}
	if !slices.Equal(sidecars, want) {
		t.Errorf("the rendered pod's native sidecars = %+v, want %+v", sidecars, want)
	}
}

func TestServiceResolvesForgejo(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues(t))
	s := m.ForgejoService
	if s.Metadata.Name != ForgejoName || s.Metadata.Namespace != DefaultNamespace {
		t.Errorf("the Service is %s/%s, want %s/%s", s.Metadata.Namespace, s.Metadata.Name, DefaultNamespace, ForgejoName)
	}
	if s.Spec.Type != "ExternalName" {
		t.Errorf("the Service type = %q, want ExternalName", s.Spec.Type)
	}
	if got, want := s.Spec.ExternalName, "forgejo.forgejo.svc.cluster.local"; got != want {
		t.Errorf("the Service resolves to %q, want %q", got, want)
	}
	if len(s.Spec.Ports) != 1 || s.Spec.Ports[0].Port != ForgejoPort || s.Spec.Ports[0].Protocol != "TCP" {
		t.Errorf("the Service publishes %+v, want one TCP port %d", s.Spec.Ports, ForgejoPort)
	}

	v := goldenValues(t)
	v.ForgejoService, v.ForgejoNamespace = "forge-prod", "ci"
	m = mustBuild(t, v)
	if got, want := m.ForgejoService.Spec.ExternalName, "forge-prod.ci.svc.cluster.local"; got != want {
		t.Errorf("a named target resolves to %q, want %q", got, want)
	}
}

func TestClaimsCarryTheDefaults(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues(t))
	for _, tc := range []struct {
		name  string
		claim PersistentVolumeClaim
	}{
		{TownStateClaim, m.TownStateClaim},
		{LandingWorkClaim, m.LandingWorkClaim},
		{DoltBackupClaim, *m.DoltBackupClaim},
	} {
		claim := tc.claim
		if claim.Metadata.Name != tc.name || claim.Metadata.Namespace != DefaultNamespace {
			t.Errorf("the claim is %s/%s, want %s/%s", claim.Metadata.Namespace, claim.Metadata.Name, DefaultNamespace, tc.name)
		}
		if !slices.Equal(claim.Spec.AccessModes, []string{"ReadWriteOnce"}) {
			t.Errorf("the %s claim's access modes = %q, want ReadWriteOnce", tc.name, claim.Spec.AccessModes)
		}
		if got := claim.Spec.StorageClassName; got != DefaultStorageClass {
			t.Errorf("the %s claim's class = %q, want %q", tc.name, got, DefaultStorageClass)
		}
		if got := claim.Spec.Resources.Requests["storage"]; got != "20Gi" {
			t.Errorf("the %s claim's size = %q, want 20Gi", tc.name, got)
		}
		if got := claim.Metadata.Annotations[SizeEnforcedAnnotation]; got != "false" {
			t.Errorf("the %s claim's %s annotation = %q, want false", tc.name, SizeEnforcedAnnotation, got)
		}
	}
}

// TestSizeAnnotationOnlyOnTheUnenforcedClass holds the other branch: a class
// whose provisioner enforces the size carries no annotation, so the claim does
// not repeat a warning that does not apply.
func TestSizeAnnotationOnlyOnTheUnenforcedClass(t *testing.T) {
	t.Parallel()
	v := goldenValues(t)
	v.StorageClass = "standard-rwo"
	m := mustBuild(t, v)
	for _, claim := range []PersistentVolumeClaim{m.TownStateClaim, m.LandingWorkClaim, *m.DoltBackupClaim} {
		if got := claim.Spec.StorageClassName; got != "standard-rwo" {
			t.Errorf("the %s claim's class = %q, want standard-rwo", claim.Metadata.Name, got)
		}
		if value, ok := claim.Metadata.Annotations[SizeEnforcedAnnotation]; ok {
			t.Errorf("the %s claim on an enforcing class carries %s: %q", claim.Metadata.Name, SizeEnforcedAnnotation, value)
		}
	}
}

func TestNamespaceIsClusterScoped(t *testing.T) {
	t.Parallel()
	n := mustBuild(t, goldenValues(t)).Namespace
	if n.Metadata.Name != DefaultNamespace {
		t.Errorf("the Namespace is %q, want %q", n.Metadata.Name, DefaultNamespace)
	}
	if n.Metadata.Namespace != "" {
		t.Errorf("the Namespace carries the namespace field %q; a namespace is cluster-scoped", n.Metadata.Namespace)
	}
	if n.Kind != "Namespace" {
		t.Errorf("the object's kind = %q, want Namespace", n.Kind)
	}
}

// TestSecretsHoldNoBytes holds the renderer's promise: one Secret per manifest
// entry, its name and source named, and an empty placeholder where the operator
// puts the value.
func TestSecretsHoldNoBytes(t *testing.T) {
	t.Parallel()
	v := goldenValues(t)
	m := mustBuild(t, v)
	// The cloud check key's Secret and the daemon-openshell Secret follow the
	// entries; TestCloudCheckKeyIsOptional and TestOpenShellSecretHasOneKeyPerFile
	// hold their shapes.
	if len(m.Secrets) != len(v.Secrets)+2 {
		t.Fatalf("the renderer wrote %d Secrets for %d manifest entries, the cloud check key's and the openshell Secret", len(m.Secrets), len(v.Secrets))
	}
	for i, file := range v.Secrets {
		s := m.Secrets[i]
		if got, want := s.Metadata.Name, SecretNamePrefix+file.Name; got != want {
			t.Errorf("entry %q rendered as Secret %q, want %q", file.Name, got, want)
		}
		if s.Metadata.Namespace != DefaultNamespace {
			t.Errorf("Secret %s lands in %q, want %q", s.Metadata.Name, s.Metadata.Namespace, DefaultNamespace)
		}
		if got := s.Metadata.Annotations[SourceFileAnnotation]; got != file.Name {
			t.Errorf("Secret %s names its source %q, want %q", s.Metadata.Name, got, file.Name)
		}
		if len(s.StringData) != 1 {
			t.Errorf("Secret %s holds %d keys, want only its placeholder", s.Metadata.Name, len(s.StringData))
		}
		if got, ok := s.StringData[file.Name]; !ok || got != "" {
			t.Errorf("Secret %s's placeholder for %q = %q (present %t), want an empty string", s.Metadata.Name, file.Name, got, ok)
		}
	}
}

// TestCloudCheckKeyIsOptional: the operator's gt-cloud-check-gcp Secret is
// mounted at the patrol's default key path, with key.json as its one data key,
// only when Values.CloudCheckKey says the operator has the key file; a rehearsal
// never mounts it (gt-c57pax).
func TestCloudCheckKeyIsOptional(t *testing.T) {
	t.Parallel()
	mountAt := func(m Manifests) *VolumeMount {
		return volumeMountAt(m.Deployment.Spec.Template.Spec.Containers[0].VolumeMounts, CloudCheckKeyPath)
	}
	volumeNamed := func(m Manifests) (Volume, bool) {
		for _, v := range m.Deployment.Spec.Template.Spec.Volumes {
			if v.Name == CloudCheckKeySecretName {
				return v, true
			}
		}
		return Volume{}, false
	}
	secretNamed := func(m Manifests) (Secret, bool) {
		for _, s := range m.Secrets {
			if s.Metadata.Name == CloudCheckKeySecretName {
				return s, true
			}
		}
		return Secret{}, false
	}

	t.Run("configured", func(t *testing.T) {
		t.Parallel()
		m := mustBuild(t, goldenValues(t))

		mount := mountAt(m)
		if mount == nil {
			t.Fatalf("the pod does not mount %s", CloudCheckKeyPath)
		}
		if mount.Name != CloudCheckKeySecretName || mount.SubPath != CloudCheckKeyKey || !mount.ReadOnly {
			t.Errorf("the mount = %+v, want a read-only subPath of %s from %s", *mount, CloudCheckKeyKey, CloudCheckKeySecretName)
		}
		vol, ok := volumeNamed(m)
		if !ok || vol.Secret == nil || vol.Secret.SecretName != CloudCheckKeySecretName {
			t.Fatalf("the cloud check key volume = %+v (present %t), want the %s Secret", vol, ok, CloudCheckKeySecretName)
		}
		if len(vol.Secret.Items) != 1 || vol.Secret.Items[0].Key != CloudCheckKeyKey || vol.Secret.Items[0].Path != CloudCheckKeyKey {
			t.Errorf("the cloud check key volume items = %+v, want the %s key", vol.Secret.Items, CloudCheckKeyKey)
		}
		s, ok := secretNamed(m)
		if !ok {
			t.Fatalf("the render writes no %s Secret", CloudCheckKeySecretName)
		}
		if got := s.Metadata.Annotations[SourceFileAnnotation]; got != CloudCheckKeyFile {
			t.Errorf("the Secret's source = %q, want %q", got, CloudCheckKeyFile)
		}
		if got, ok := s.StringData[CloudCheckKeyKey]; !ok || got != "" {
			t.Errorf("the Secret's %s placeholder = %q (present %t), want an empty string", CloudCheckKeyKey, got, ok)
		}
	})

	t.Run("not configured", func(t *testing.T) {
		t.Parallel()
		v := goldenValues(t)
		v.CloudCheckKey = false
		m := mustBuild(t, v)
		if mount := mountAt(m); mount != nil {
			t.Errorf("the pod mounts %s with no configured key", CloudCheckKeyPath)
		}
		if _, ok := volumeNamed(m); ok {
			t.Error("the pod carries the cloud check key volume with no configured key")
		}
		if _, ok := secretNamed(m); ok {
			t.Error("the render writes the cloud check key Secret with no configured key")
		}
	})

	t.Run("a rehearsal never mounts it", func(t *testing.T) {
		t.Parallel()
		v := rehearsalValues(t)
		v.CloudCheckKey = true
		m := mustBuild(t, v)
		if mount := mountAt(m); mount != nil {
			t.Errorf("the rehearsal mounts %s", CloudCheckKeyPath)
		}
		if _, ok := volumeNamed(m); ok {
			t.Error("the rehearsal carries the cloud check key volume")
		}
	})
}

// TestSMTPPasswordSecretIsOptional: the operator's gt-smtp Secret is mounted
// read only at config.DefaultSMTPPassFile as smtp.env at mode 0400, only when
// Values.SMTPPassword is set; a rehearsal never mounts it (gt-9h6x3j).
func TestSMTPPasswordSecretIsOptional(t *testing.T) {
	t.Parallel()
	configured := goldenValues(t)
	configured.SMTPPassword = true
	rehearsal := rehearsalValues(t)
	rehearsal.SMTPPassword = true
	for _, tc := range []struct {
		name string
		v    Values
		want bool
	}{{"configured", configured, true}, {"not configured", goldenValues(t), false}, {"a rehearsal", rehearsal, false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := mustBuild(t, tc.v)
			pod := m.Deployment.Spec.Template.Spec
			mount := volumeMountAt(pod.Containers[0].VolumeMounts, config.DefaultSMTPPassFile)
			if (mount != nil) != tc.want {
				t.Fatalf("the pod mounts %s = %t, want %t", config.DefaultSMTPPassFile, mount != nil, tc.want)
			}
			if tc.want && (mount.Name != SMTPSecretName || mount.SubPath != SMTPSecretKey || !mount.ReadOnly) {
				t.Errorf("the mount = %+v, want a read-only subPath of %s from %s", *mount, SMTPSecretKey, SMTPSecretName)
			}
			vols, secrets := 0, 0
			for _, v := range pod.Volumes {
				if v.Name != SMTPSecretName {
					continue
				}
				vols++
				if v.Secret == nil || v.Secret.DefaultMode == nil || *v.Secret.DefaultMode != 0o400 || len(v.Secret.Items) != 1 || v.Secret.Items[0].Key != SMTPSecretKey {
					t.Errorf("the smtp volume = %+v, want one %s item at mode 0400", v.Secret, SMTPSecretKey)
				}
			}
			for _, s := range m.Secrets {
				if s.Metadata.Name != SMTPSecretName {
					continue
				}
				secrets++
				if s.Metadata.Annotations[SourceFileAnnotation] != SMTPSecretFile {
					t.Errorf("the smtp Secret's source = %q, want %q", s.Metadata.Annotations[SourceFileAnnotation], SMTPSecretFile)
				}
				if got, ok := s.StringData[SMTPSecretKey]; !ok || got != "" {
					t.Errorf("the smtp Secret's %s placeholder = %q (present %t), want an empty string", SMTPSecretKey, got, ok)
				}
			}
			if (vols == 1) != tc.want || (secrets == 1) != tc.want {
				t.Errorf("the smtp volumes = %d and Secrets = %d, want both present %t", vols, secrets, tc.want)
			}
		})
	}
}

// TestDeepSeekBalanceKeySecretIsOptional: the operator's gt-deepseek-balance
// Secret is mounted at the patrol's default key file, with deepseek.env as its
// one data key, only when Values.DeepSeekBalanceKey says the operator has the
// key file; a rehearsal never mounts it, and the key's content never enters a
// manifest (gt-hfcssw).
func TestDeepSeekBalanceKeySecretIsOptional(t *testing.T) {
	t.Parallel()
	mountAt := func(m Manifests) *VolumeMount {
		return volumeMountAt(m.Deployment.Spec.Template.Spec.Containers[0].VolumeMounts, DeepSeekBalancePath)
	}
	volumeNamed := func(m Manifests) (Volume, bool) {
		for _, v := range m.Deployment.Spec.Template.Spec.Volumes {
			if v.Name == DeepSeekBalanceSecretName {
				return v, true
			}
		}
		return Volume{}, false
	}
	secretNamed := func(m Manifests) (Secret, bool) {
		for _, s := range m.Secrets {
			if s.Metadata.Name == DeepSeekBalanceSecretName {
				return s, true
			}
		}
		return Secret{}, false
	}

	t.Run("configured", func(t *testing.T) {
		t.Parallel()
		v := goldenValues(t)
		v.DeepSeekBalanceKey = true
		m := mustBuild(t, v)

		mount := mountAt(m)
		if mount == nil {
			t.Fatalf("the pod does not mount %s", DeepSeekBalancePath)
		}
		if mount.Name != DeepSeekBalanceSecretName || mount.SubPath != DeepSeekBalanceKey || !mount.ReadOnly {
			t.Errorf("the mount = %+v, want a read-only subPath of %s from %s", *mount, DeepSeekBalanceKey, DeepSeekBalanceSecretName)
		}
		vol, ok := volumeNamed(m)
		if !ok || vol.Secret == nil || vol.Secret.SecretName != DeepSeekBalanceSecretName {
			t.Fatalf("the deepseek balance volume = %+v (present %t), want the %s Secret", vol, ok, DeepSeekBalanceSecretName)
		}
		if len(vol.Secret.Items) != 1 || vol.Secret.Items[0].Key != DeepSeekBalanceKey || vol.Secret.Items[0].Path != DeepSeekBalanceKey {
			t.Errorf("the deepseek balance volume items = %+v, want the %s key", vol.Secret.Items, DeepSeekBalanceKey)
		}
		s, ok := secretNamed(m)
		if !ok {
			t.Fatalf("the render writes no %s Secret", DeepSeekBalanceSecretName)
		}
		if got := s.Metadata.Annotations[SourceFileAnnotation]; got != DeepSeekBalanceFile {
			t.Errorf("the Secret's source = %q, want %q", got, DeepSeekBalanceFile)
		}
		if got, ok := s.StringData[DeepSeekBalanceKey]; !ok || got != "" {
			t.Errorf("the Secret's %s placeholder = %q (present %t), want an empty string", DeepSeekBalanceKey, got, ok)
		}
	})

	t.Run("not configured", func(t *testing.T) {
		t.Parallel()
		m := mustBuild(t, goldenValues(t))
		if mount := mountAt(m); mount != nil {
			t.Errorf("the pod mounts %s with no configured key", DeepSeekBalancePath)
		}
		if _, ok := volumeNamed(m); ok {
			t.Error("the pod carries the deepseek balance volume with no configured key")
		}
		if _, ok := secretNamed(m); ok {
			t.Error("the render writes the deepseek balance key Secret with no configured key")
		}
	})

	t.Run("a rehearsal never mounts it", func(t *testing.T) {
		t.Parallel()
		v := rehearsalValues(t)
		v.DeepSeekBalanceKey = true
		m := mustBuild(t, v)
		if mount := mountAt(m); mount != nil {
			t.Errorf("the rehearsal mounts %s", DeepSeekBalancePath)
		}
		if _, ok := volumeNamed(m); ok {
			t.Error("the rehearsal carries the deepseek balance volume")
		}
		if _, ok := secretNamed(m); ok {
			t.Error("the rehearsal renders the deepseek balance key Secret")
		}
	})
}

// TestHMConfigIsAnOptionalSecretReference: hm reads its database and its
// embedder and reranker from the one JSON file HM_CONFIG names, so the pod
// mounts the gt-hm-config Secret's key as that file, and sets HM_CONFIG to it,
// only when the render says the derived file exists. The manifest carries no
// password: the Secret's placeholder is empty (gt-7vrjuo).
func TestHMConfigIsAnOptionalSecretReference(t *testing.T) {
	t.Parallel()
	envValue := func(m Manifests, name string) (string, bool) {
		for _, e := range m.Deployment.Spec.Template.Spec.Containers[0].Env {
			if e.Name == name {
				return e.Value, true
			}
		}
		return "", false
	}
	secretNamed := func(m Manifests) (Secret, bool) {
		for _, s := range m.Secrets {
			if s.Metadata.Name == HMConfigSecretName {
				return s, true
			}
		}
		return Secret{}, false
	}

	t.Run("configured", func(t *testing.T) {
		t.Parallel()
		v := goldenValues(t)
		v.HMConfig = true
		m := mustBuild(t, v)

		mount := volumeMountAt(m.Deployment.Spec.Template.Spec.Containers[0].VolumeMounts, HMConfigPath)
		if mount == nil {
			t.Fatalf("the pod does not mount %s", HMConfigPath)
		}
		if mount.Name != HMConfigSecretName || mount.SubPath != HMConfigKey || !mount.ReadOnly {
			t.Errorf("the mount = %+v, want a read-only subPath of %s from %s", *mount, HMConfigKey, HMConfigSecretName)
		}
		var vol *Volume
		for i, candidate := range m.Deployment.Spec.Template.Spec.Volumes {
			if candidate.Name == HMConfigSecretName {
				vol = &m.Deployment.Spec.Template.Spec.Volumes[i]
			}
		}
		if vol == nil || vol.Secret == nil || vol.Secret.SecretName != HMConfigSecretName {
			t.Fatalf("the hm config volume = %+v, want the %s Secret", vol, HMConfigSecretName)
		}
		if len(vol.Secret.Items) != 1 || vol.Secret.Items[0].Key != HMConfigKey || vol.Secret.Items[0].Path != HMConfigKey {
			t.Errorf("the hm config volume items = %+v, want the %s key", vol.Secret.Items, HMConfigKey)
		}
		if got, ok := envValue(m, hmConfigEnv); !ok || got != HMConfigPath {
			t.Errorf("%s = %q (present %t), want the mounted path %s", hmConfigEnv, got, ok, HMConfigPath)
		}
		// The derived file names the embedder and the reranker at DoltHostName, the
		// name the pod's hostAliases maps to the host gateway, so those URLs reach
		// the host at the gateway address the render was given.
		aliases := m.Deployment.Spec.Template.Spec.HostAliases
		if len(aliases) != 1 || aliases[0].IP != v.HostGatewayIP || !slices.Contains(aliases[0].Hostnames, DoltHostName) {
			t.Errorf("hostAliases = %+v, want %s mapped to the host gateway %s", aliases, DoltHostName, v.HostGatewayIP)
		}
		s, ok := secretNamed(m)
		if !ok {
			t.Fatalf("the render writes no %s Secret", HMConfigSecretName)
		}
		if got := s.Metadata.Annotations[SourceFileAnnotation]; got != HMConfigSource {
			t.Errorf("the Secret's source = %q, want %q", got, HMConfigSource)
		}
		for key, value := range s.StringData {
			if value != "" {
				t.Errorf("the Secret's %s placeholder carries a value; the manifest must hold no config", key)
			}
		}
	})

	t.Run("not configured", func(t *testing.T) {
		t.Parallel()
		m := mustBuild(t, goldenValues(t))
		if mount := volumeMountAt(m.Deployment.Spec.Template.Spec.Containers[0].VolumeMounts, HMConfigPath); mount != nil {
			t.Errorf("the pod mounts %s with no derived hm config", HMConfigPath)
		}
		if _, ok := envValue(m, hmConfigEnv); ok {
			t.Errorf("the pod sets %s with no derived hm config mounted, so hm would read a path no Secret fills", hmConfigEnv)
		}
		if _, ok := secretNamed(m); ok {
			t.Error("the render writes the hm config Secret with no derived hm config")
		}
	})

	t.Run("a rehearsal refuses it", func(t *testing.T) {
		t.Parallel()
		v := rehearsalValues(t)
		v.HMConfig = true
		if _, err := Build(v); err == nil || !strings.Contains(err.Error(), "Values.HMConfig") {
			t.Errorf("Build with a rehearsal and HMConfig: err = %v, want a refusal naming Values.HMConfig", err)
		}
	})
}

// mountFor returns the mount of one volume.
func mountFor(volume string) (Mount, bool) {
	for _, m := range Mounts {
		if m.Volume == volume {
			return m, true
		}
	}
	return Mount{}, false
}

// checkMount returns what drifts between mount and the split m: a daemon-owned
// row the town-state mount lacks or holds out of the split's order, a row the
// split gives a session, an entry that is absolute or resolves outside the mount,
// and any row a mount other than the town-state one carries. It returns the
// findings instead of failing, so a fixture that must drift drives this check.
func checkMount(mount Mount, m *manifestdata.Manifest) []string {
	var want []string
	if mount.Volume == TownStateClaim {
		want = ownedBy(m, manifestdata.OwnerDaemon)
	}
	var findings []string
	if !slices.Equal(mount.Entries, want) {
		findings = append(findings, fmt.Sprintf("the %s mount carries %q, want %q: the split's daemon-owned rows, in the split's order", mount.Volume, mount.Entries, want))
	}
	sessionPaths := ownedBy(m, manifestdata.OwnerSession)
	for _, p := range mount.Entries {
		if slices.Contains(sessionPaths, p) {
			findings = append(findings, fmt.Sprintf("the %s volume carries the session-owned path %q", mount.Volume, p))
		}
		if path.IsAbs(p) {
			findings = append(findings, fmt.Sprintf("the %s volume carries %q, an absolute path; entries are relative to the town root", mount.Volume, p))
			continue
		}
		if joined := path.Join(mount.Path, p); !strings.HasPrefix(joined, mount.Path+"/") {
			findings = append(findings, fmt.Sprintf("the %s entry %q resolves to %q, outside the mount %q", mount.Volume, p, joined, mount.Path))
		}
	}
	return findings
}

// TestMountsMatchTheTownStateManifest holds the pod's real mount table to the
// town-state split. The town-state claim's contents come from `gt town state
// export`, which carries the daemon-owned rows and nothing else, so a
// session-owned tree never lands in the volume even though the mount path is the
// town root's own prefix.
func TestMountsMatchTheTownStateManifest(t *testing.T) {
	t.Parallel()
	manifest := (*manifestdata.Manifest)(townstate.Default())
	daemonPaths, sessionPaths := ownedBy(manifest, manifestdata.OwnerDaemon), ownedBy(manifest, manifestdata.OwnerSession)
	if len(daemonPaths) == 0 || len(sessionPaths) == 0 {
		t.Fatalf("the manifest split into %d daemon-owned and %d session-owned entries; a check over either empty set would pass for the wrong reason", len(daemonPaths), len(sessionPaths))
	}

	townState, ok := mountFor(TownStateClaim)
	if !ok {
		t.Fatalf("Mounts holds no %s volume, so no daemon-owned path is mounted", TownStateClaim)
	}
	if townState.Path != TownRootPath {
		t.Errorf("the %s mount is at %q, want the town root %q", TownStateClaim, townState.Path, TownRootPath)
	}
	for _, m := range Mounts {
		for _, finding := range checkMount(m, manifest) {
			t.Error(finding)
		}
	}

	// The landing and tmp mounts are at the paths the daemon's settings name:
	// patrols.landing_worker.work_root and the agent env blocks' GOTMPDIR and
	// TMPDIR.
	landing, ok := mountFor(LandingWorkClaim)
	if !ok {
		t.Fatalf("Mounts holds no %s volume", LandingWorkClaim)
	}
	if got, want := landing.Path, "/Users/sloan/gt-landing.noindex"; got != want || LandingWorkPath != want {
		t.Errorf("the %s mount is at %q and LandingWorkPath is %q, want the setting's %q", LandingWorkClaim, got, LandingWorkPath, want)
	}
	tmp, ok := mountFor(TempVolume)
	if !ok {
		t.Fatalf("Mounts holds no %s volume", TempVolume)
	}
	if got, want := tmp.Path, "/Users/Shared/gt-gotmp.noindex"; got != want || TempPath != want {
		t.Errorf("the %s mount is at %q and TempPath is %q, want the settings' %q", TempVolume, got, TempPath, want)
	}
	backup, ok := mountFor(DoltBackupClaim)
	if !ok {
		t.Fatalf("Mounts holds no %s volume", DoltBackupClaim)
	}
	if got, want := backup.Path, DoltBackupPath; got != want {
		t.Errorf("the %s mount is at %q and DoltBackupPath is %q, want the compose mount's %q", DoltBackupClaim, got, DoltBackupPath, want)
	}
	for _, p := range []string{TownRootPath, LandingWorkPath, DoltBackupPath, TempPath} {
		if !path.IsAbs(p) {
			t.Errorf("the mount path %q is not absolute; the pod mounts it at the path the container uses", p)
		}
	}

	// Each mount the live compose daemon carries beyond the town bind and the
	// Secrets has a row in the render or a named reason it has none.
	// TestEveryComposeMountHasAPodAnswer holds the table's own rows.
	rendered := mustBuild(t, goldenValues(t)).Deployment.Spec.Template.Spec.Containers[0].VolumeMounts
	for _, m := range composeMounts {
		if finding := podAnswerFinding(m, rendered); finding != "" {
			t.Error(finding)
		}
	}
}

// TestMountCheckReportsDrift drives every branch of checkMount against a split
// this test owns: a mount that matches passes, and each drift is reported under
// a finding naming it.
func TestMountCheckReportsDrift(t *testing.T) {
	t.Parallel()
	split := &townstate.Manifest{Entries: []townstate.Entry{
		{Path: "daemon", Owner: townstate.OwnerDaemon, Why: "fixture"},
		{Path: "logs", Owner: townstate.OwnerDaemon, Why: "fixture"},
		{Path: "<rig>/polecats", Owner: townstate.OwnerSession, Why: "fixture"},
	}}
	escaping := &townstate.Manifest{Entries: []townstate.Entry{
		{Path: "../escape", Owner: townstate.OwnerDaemon, Why: "fixture"},
	}}
	absolute := &townstate.Manifest{Entries: []townstate.Entry{
		{Path: "/etc/passwd", Owner: townstate.OwnerDaemon, Why: "fixture"},
	}}
	town := func(entries ...string) Mount {
		return Mount{Volume: TownStateClaim, Path: TownRootPath, Entries: entries}
	}
	tests := []struct {
		name  string
		split *townstate.Manifest
		mount Mount
		// want names a finding the check must report; "" means it reports none.
		want string
	}{
		{"a mount that matches the split", split, town("daemon", "logs"), ""},
		{"a session-owned row carried", split, town("daemon", "logs", "<rig>/polecats"), `the session-owned path "<rig>/polecats"`},
		{"a daemon-owned row missing", split, town("daemon"), `carries ["daemon"]`},
		{"a daemon-owned row out of order", split, town("logs", "daemon"), `carries ["logs" "daemon"]`},
		{"an entry that resolves outside the mount", escaping, town("../escape"), `resolves to "/Users/sloan/escape", outside the mount`},
		{"an absolute entry", absolute, town("/etc/passwd"), "an absolute path"},
		{"a row on a volume that holds none", split, Mount{Volume: LandingWorkClaim, Path: LandingWorkPath, Entries: []string{"daemon"}}, `carries ["daemon"], want []`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			findings := checkMount(tc.mount, (*manifestdata.Manifest)(tc.split))
			if tc.want == "" {
				if len(findings) != 0 {
					t.Errorf("checkMount reported %q for a mount that matches the split", findings)
				}
				return
			}
			if !slices.ContainsFunc(findings, func(f string) bool { return strings.Contains(f, tc.want) }) {
				t.Errorf("checkMount reported %q, want a finding naming %q", findings, tc.want)
			}
		})
	}
}

// failingWriter fails every write, so Render's error path is driven through a
// writer that cannot accept the stream.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("the disk is full") }

func TestRenderReportsAWriteError(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues(t))
	err := Render(failingWriter{}, m)
	if err == nil {
		t.Fatal("Render = no error, want the writer's error")
	}
	if !strings.Contains(err.Error(), "the disk is full") {
		t.Errorf("Render reported %q, want the writer's error", err)
	}
}

// TestGoldenMismatchIsReported drives compareGolden, the comparison the golden
// tests use, in whichever mode the run is in: a document that matches its golden
// must pass, and one that differs must be reported, so a hand-edited golden or a
// comparison that stopped comparing fails loudly, under -update too.
func TestGoldenMismatchIsReported(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const file = "claim.yaml"
	if err := os.WriteFile(filepath.Join(dir, file), []byte("apiVersion: v1\n"), 0o644); err != nil {
		t.Fatalf("writing the golden: %v", err)
	}

	matched := &goldenRecorder{}
	compareGolden(matched, dir, file, []byte("apiVersion: v1\n"))
	if len(matched.messages) != 0 {
		t.Fatalf("comparing a document with its own golden reported %q, want no failure", matched.messages)
	}

	mismatched := &goldenRecorder{}
	compareGolden(mismatched, dir, file, []byte("kind: PersistentVolumeClaim\n"))
	if len(mismatched.messages) != 1 || !strings.Contains(mismatched.messages[0], file) {
		t.Errorf("comparing a different document reported %q, want one failure naming %s", mismatched.messages, file)
	}
}

// withoutSecret returns files without the entry named name.
func withoutSecret(files []templates.SecretFile, name string) []templates.SecretFile {
	out := make([]templates.SecretFile, 0, len(files))
	for _, file := range files {
		if file.Name != name {
			out = append(out, file)
		}
	}
	return out
}

// TestRefusesATagAndAnUnconfirmedOwner drives the two refusals the Deployment
// depends on: an image tag (the pod must run the commit the values file
// records) and a render without the single-owner acknowledgement.
func TestRefusesATagAndAnUnconfirmedOwner(t *testing.T) {
	t.Parallel()

	v := goldenValues(t)
	v.Image = "registry.example.com/gt/gastown-daemon:v1"
	_, err := Build(v)
	if err == nil || !strings.Contains(err.Error(), "Values.Image") {
		t.Fatalf("Build with an image tag = %v, want a refusal naming Values.Image", err)
	}

	v = goldenValues(t)
	v.ConfirmContainerStopped = false
	_, err = Build(v)
	if err == nil {
		t.Fatal("Build without ConfirmContainerStopped = a render, want the single-owner refusal")
	}
	if !strings.Contains(err.Error(), "the Docker Desktop container owns the town until it is stopped") {
		t.Errorf("Build without ConfirmContainerStopped refused with %q, want the single-owner reason", err)
	}
}

// testPolecatImage is the polecat image digest the polecat-image golden records,
// shaped as the values file writes one. Its repository and digest differ from the
// daemon's and the relays', so a test cannot pass one off as another.
const testPolecatImage = "registry.example.com/gt/gastown-polecat@sha256:" +
	"5e7a1c0d9b3f24e68a0c1d7f9b2e4a6c8d0f1b3e5a7c9d2f4b6e8a0c1d3f5b7e"

// TestPolecatImageIsAnnotatedAndProjected holds a digest PolecatImage to the pod
// template's annotation, to a read-only downward-API file at PolecatImagePath, and
// to the golden that shows both.
func TestPolecatImageIsAnnotatedAndProjected(t *testing.T) {
	t.Parallel()
	v := goldenValues(t)
	v.PolecatImage = testPolecatImage
	m := mustBuild(t, v)
	compareGolden(t, filepath.Join(packageDir(t), "testdata"), "deployment-polecat-image.yaml", document(t, m.Deployment))

	pod := m.Deployment.Spec.Template
	if got := pod.Metadata.Annotations["gastown.dev/polecat-image"]; got != testPolecatImage {
		t.Errorf("the pod template's gastown.dev/polecat-image annotation = %q, want the digest %q", got, testPolecatImage)
	}

	var vol *Volume
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == "polecat-image" {
			vol = &pod.Spec.Volumes[i]
		}
	}
	if vol == nil || vol.DownwardAPI == nil {
		t.Fatalf("the pod carries no downward-API volume named polecat-image: %+v", pod.Spec.Volumes)
	}
	items := vol.DownwardAPI.Items
	if len(items) != 1 || items[0].Path != "polecat-image" || items[0].FieldRef == nil ||
		items[0].FieldRef.FieldPath != "metadata.annotations['gastown.dev/polecat-image']" {
		t.Errorf("the volume's items = %+v, want the annotation projected as the file polecat-image", items)
	}
	if mode := vol.DownwardAPI.DefaultMode; mode == nil || *mode != 0o444 {
		t.Errorf("the volume's defaultMode = %v, want 0444: the file is read-only", mode)
	}

	var mount *VolumeMount
	for i := range pod.Spec.Containers[0].VolumeMounts {
		if pod.Spec.Containers[0].VolumeMounts[i].MountPath == "/run/gt/image/polecat-image" {
			mount = &pod.Spec.Containers[0].VolumeMounts[i]
		}
	}
	if mount == nil {
		t.Fatal("the daemon container mounts nothing at /run/gt/image/polecat-image")
	}
	if mount.Name != "polecat-image" || mount.SubPath != "polecat-image" || !mount.ReadOnly {
		t.Errorf("the polecat-image mount = %+v, want the volume's file read-only by subPath", mount)
	}
}

// TestPolecatImageEmptyRendersToday holds the Deployment with no PolecatImage to
// the golden the render wrote before the field existed, byte for byte.
func TestPolecatImageEmptyRendersToday(t *testing.T) {
	t.Parallel()
	v := goldenValues(t)
	v.PolecatImage = ""
	m := mustBuild(t, v)
	compareGolden(t, filepath.Join(packageDir(t), "testdata"), "deployment.yaml", document(t, m.Deployment))
}

// TestPolecatImageRefusesATag holds a tag, a digest-less reference and a short
// digest to a refusal that names the field and the value, as ProxyImage's does.
func TestPolecatImageRefusesATag(t *testing.T) {
	t.Parallel()
	for _, image := range []string{
		"registry.example.com/gt/gastown-polecat:1.8.0.3",
		"registry.example.com/gt/gastown-polecat",
		"registry.example.com/gt/gastown-polecat@sha256:FEEDFACE",
	} {
		v := goldenValues(t)
		v.PolecatImage = image
		_, err := Build(v)
		if err == nil {
			t.Errorf("Build with PolecatImage %q = a render, want a refusal", image)
			continue
		}
		if !strings.Contains(err.Error(), "Values.PolecatImage") || !strings.Contains(err.Error(), image) {
			t.Errorf("Build refused with %q, want Values.PolecatImage and the value %q named", err, image)
		}
	}
}

// TestDeploymentGolden holds the Deployment to its golden and to the shape the
// pod relies on: one replica under Recreate, the digest image, requests equal
// to limits, the two probes and the single-owner annotation.
func TestDeploymentGolden(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues(t))
	compareGolden(t, filepath.Join(packageDir(t), "testdata"), "deployment.yaml", document(t, m.Deployment))

	d := m.Deployment
	if d.Spec.Replicas != 1 {
		t.Errorf("the Deployment runs %d replicas, want 1: two daemons would share the town's volume", d.Spec.Replicas)
	}
	if d.Spec.Strategy.Type != "Recreate" {
		t.Errorf("the Deployment strategy = %q, want Recreate, so a rollout never overlaps two pods", d.Spec.Strategy.Type)
	}
	if got := d.Metadata.Annotations[TownOwnerAnnotation]; got != TownOwnerPod {
		t.Errorf("the Deployment %s annotation = %q, want %q", TownOwnerAnnotation, got, TownOwnerPod)
	}
	if got := d.Spec.Template.Spec.ServiceAccountName; got != ServiceAccountName {
		t.Errorf("the pod runs as service account %q, want %q", got, ServiceAccountName)
	}
	if got := *d.Spec.Template.Spec.TerminationGracePeriodSeconds; got < int64(MinimumTerminationGraceSeconds) {
		t.Errorf("the pod's grace period is %ds, want at least %ds", got, MinimumTerminationGraceSeconds)
	}

	c := d.Spec.Template.Spec.Containers[0]
	if c.Image != testImage {
		t.Errorf("the container image = %q, want the digest %q", c.Image, testImage)
	}
	if !strings.Contains(c.Image, "@sha256:") {
		t.Errorf("the container image %q is not by digest", c.Image)
	}
	if !maps.Equal(c.Resources.Requests, c.Resources.Limits) {
		t.Errorf("the container requests %v and limits %v; requests equal limits", c.Resources.Requests, c.Resources.Limits)
	}
	if c.ReadinessProbe == nil || c.LivenessProbe == nil {
		t.Fatalf("the container carries readiness %v and liveness %v, want both", c.ReadinessProbe, c.LivenessProbe)
	}
	if c.LivenessProbe.PeriodSeconds <= c.ReadinessProbe.PeriodSeconds || c.LivenessProbe.FailureThreshold <= c.ReadinessProbe.FailureThreshold {
		t.Errorf("the liveness probe (%ds period, %d failures) is not looser than readiness (%ds, %d)",
			c.LivenessProbe.PeriodSeconds, c.LivenessProbe.FailureThreshold,
			c.ReadinessProbe.PeriodSeconds, c.ReadinessProbe.FailureThreshold)
	}
}

// TestReadinessProbeByRender holds each render's readiness probe: gt status
// --line --ready exits 0 for a fresh report with every non-green field recorded
// or an attention row, so a pod with an accepted non-green state or a person's
// queue becomes Ready. A rehearsal pod has no Dolt, so that answer can never be
// reached there; it runs gt daemon status, which exits 0 for a running daemon
// and 3 for one that is not, proving what a rehearsal can. The timings stay as
// they were.
func TestReadinessProbeByRender(t *testing.T) {
	t.Parallel()
	renders := []struct {
		name string
		v    Values
		want []string
	}{
		{"standard", goldenValues(t), []string{"gt", "status", "--line", "--ready"}},
		{"rehearsal", rehearsalValues(t), []string{"gt", "daemon", "status"}},
	}
	for _, r := range renders {
		c := mustBuild(t, r.v).Deployment.Spec.Template.Spec.Containers[0]
		if c.ReadinessProbe == nil || c.ReadinessProbe.Exec == nil {
			t.Fatalf("the %s render's container carries no exec readiness probe", r.name)
		}
		if got := c.ReadinessProbe.Exec.Command; !slices.Equal(got, r.want) {
			t.Errorf("the %s render's readiness probe runs %q, want %q", r.name, got, r.want)
		}
		p := c.ReadinessProbe
		if p.InitialDelaySeconds != 30 || p.PeriodSeconds != 30 || p.TimeoutSeconds != 10 || p.FailureThreshold != 3 {
			t.Errorf("the %s render's readiness timings are delay %d, period %d, timeout %d, failures %d; want 30, 30, 10, 3",
				r.name, p.InitialDelaySeconds, p.PeriodSeconds, p.TimeoutSeconds, p.FailureThreshold)
		}
	}
}

// TestLivenessProbeIsDaemonStatus holds the liveness probe to gt daemon status in
// the standard and the rehearsal render: liveness asks whether the daemon runs,
// not whether the town is ready, so a degraded town never restarts the pod.
func TestLivenessProbeIsDaemonStatus(t *testing.T) {
	t.Parallel()
	for _, r := range []struct {
		name string
		v    Values
	}{
		{"standard", goldenValues(t)},
		{"rehearsal", rehearsalValues(t)},
	} {
		c := mustBuild(t, r.v).Deployment.Spec.Template.Spec.Containers[0]
		if c.LivenessProbe == nil || c.LivenessProbe.Exec == nil {
			t.Fatalf("the %s render's container carries no exec liveness probe", r.name)
		}
		if got, want := c.LivenessProbe.Exec.Command, []string{"gt", "daemon", "status"}; !slices.Equal(got, want) {
			t.Errorf("the %s render's liveness probe runs %q, want the running check %q", r.name, got, want)
		}
	}
}

// TestDeploymentRendersAZeroGracePeriod holds that a grace period of zero renders
// as 0. An omitted terminationGracePeriodSeconds takes the cluster's default of
// 30 seconds, which is not the zero the caller named. Build defaults a zero, so
// this calls deployment, the function Build renders the pod with.
func TestDeploymentRendersAZeroGracePeriod(t *testing.T) {
	t.Parallel()

	v := goldenValues(t)
	v.TerminationGraceSeconds = 0
	var rendered struct {
		Spec struct {
			Template struct {
				Spec struct {
					TerminationGracePeriodSeconds *int64 `yaml:"terminationGracePeriodSeconds"`
				} `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	dep, err := deployment(v, DefaultNamespace)
	if err != nil {
		t.Fatalf("rendering the Deployment: %v", err)
	}
	if err := yaml.Unmarshal(document(t, dep), &rendered); err != nil {
		t.Fatalf("parsing the rendered Deployment: %v", err)
	}
	got := rendered.Spec.Template.Spec.TerminationGracePeriodSeconds
	if got == nil {
		t.Fatal("the rendered Deployment omits terminationGracePeriodSeconds, so a zero grace period takes the cluster default instead of 0")
	}
	if *got != 0 {
		t.Errorf("the rendered grace period = %d, want 0 for a zero Values.TerminationGraceSeconds", *got)
	}
}

// TestShutdownDrainFitsTheRenderedGrace holds the pod's grace period above the
// SIGTERM drain at both ends the render takes: the minimum it accepts, and the
// default it takes when Values names none (0 below). The drain runs the landing
// step's bound, then the heartbeat grace, then the Dolt stop, one after another,
// so the grace must outlast all three or the kubelet's SIGKILL lands mid-drain
// (gt-99ys4n). The drain is summed here from its three named budgets, not from
// ShutdownDrainSum, so a wrong sum cannot pass the check that relies on it.
func TestShutdownDrainFitsTheRenderedGrace(t *testing.T) {
	t.Parallel()

	drain := manifestdata.LandingStepDrainBound + manifestdata.HeartbeatSignalGrace + manifestdata.DoltStopBudget
	for _, tc := range []struct {
		name  string
		grace int
	}{
		{"the minimum", MinimumTerminationGraceSeconds},
		{"the default", 0},
	} {
		v := goldenValues(t)
		v.TerminationGraceSeconds = tc.grace
		grace := *mustBuild(t, v).Deployment.Spec.Template.Spec.TerminationGracePeriodSeconds
		if grace < int64(drain/time.Second) {
			t.Errorf("at %s the pod's grace period = %ds, under the drain %s (the landing-step bound, the heartbeat grace and the Dolt stop)", tc.name, grace, drain)
		}
	}
}

// TestPodHasNoPreStopAndGraceCoversTheDrain holds the shutdown contract: the pod
// carries no preStop hook, so SIGTERM plus the grace period is the drain. It also
// holds the arithmetic the constants' comments state: DrainBound is the sum of
// the three budgets, the minimum grace is DrainBound plus the margin, and the
// default grace is the minimum.
func TestPodHasNoPreStopAndGraceCoversTheDrain(t *testing.T) {
	t.Parallel()

	if got, want := DrainBound, manifestdata.LandingStepDrainBound+manifestdata.HeartbeatSignalGrace+manifestdata.DoltStopBudget; got != want {
		t.Errorf("DrainBound = %s, want the landing-step bound, the heartbeat grace and the Dolt stop = %s", got, want)
	}
	if got, want := MinimumTerminationGraceSeconds, int((DrainBound+terminationGraceMargin)/time.Second); got != want {
		t.Errorf("MinimumTerminationGraceSeconds = %d, want DrainBound plus the margin = %d", got, want)
	}
	if got, want := DefaultTerminationGraceSeconds, MinimumTerminationGraceSeconds; got != want {
		t.Errorf("DefaultTerminationGraceSeconds = %d, want the minimum %d", got, want)
	}

	m := mustBuild(t, goldenValues(t))
	pod := m.Deployment.Spec.Template.Spec
	if got, want := *pod.TerminationGracePeriodSeconds, int64(DefaultTerminationGraceSeconds); got != want {
		t.Errorf("the pod's grace period = %ds, want the default %ds", got, want)
	}
	if got := *pod.TerminationGracePeriodSeconds; got < int64(MinimumTerminationGraceSeconds) {
		t.Errorf("the pod's grace period = %ds, under the minimum %ds", got, MinimumTerminationGraceSeconds)
	}

	// The emitted Deployment is what an apply reads, so the hook check reads it:
	// no container may carry a lifecycle block at all.
	var rendered struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Name      string         `yaml:"name"`
						Lifecycle map[string]any `yaml:"lifecycle"`
					} `yaml:"containers"`
				} `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(document(t, m.Deployment), &rendered); err != nil {
		t.Fatalf("parsing the rendered Deployment: %v", err)
	}
	if len(rendered.Spec.Template.Spec.Containers) == 0 {
		t.Fatal("the rendered Deployment holds no container, so the hook check reads nothing")
	}
	for _, c := range rendered.Spec.Template.Spec.Containers {
		if c.Lifecycle != nil {
			t.Errorf("container %q carries a lifecycle block %v; SIGTERM plus the grace period is the drain", c.Name, c.Lifecycle)
		}
	}

	// A grace period the caller names at the floor is carried unchanged, so the
	// refusal below the floor is the only bound on the value.
	v := goldenValues(t)
	v.TerminationGraceSeconds = MinimumTerminationGraceSeconds
	if got, want := *mustBuild(t, v).Deployment.Spec.Template.Spec.TerminationGracePeriodSeconds, int64(MinimumTerminationGraceSeconds); got != want {
		t.Errorf("the pod's grace period = %ds for a caller's %ds, want the caller's value", got, want)
	}
}

// TestPodCommandEqualsTheComposeCommand renders the live compose file with the
// same credentials and holds the pod's arguments equal to its daemon command;
// an environment value that looks like a secret is refused, and the refusal
// names the key without echoing the value.
func TestPodCommandEqualsTheComposeCommand(t *testing.T) {
	t.Parallel()

	spec := templates.ComposeSpec{
		Project:        "gt-town",
		ContainerName:  "gt-daemon",
		Image:          "gt-daemon:abc1234",
		TownRoot:       TownRootPath,
		StopGrace:      templates.MinimumStopGrace,
		DoltHost:       "host.docker.internal",
		OMTokenFile:    "/host/om-daemon-token",
		OMConfigFile:   "/host/om-config.json",
		ForgeHost:      "forgejo:3000",
		ForgeTokenFile: "/host/forgejo-landing.env",
	}
	rendered, err := templates.RenderDaemonCompose(spec)
	if err != nil {
		t.Fatalf("RenderDaemonCompose: %v", err)
	}
	var composeFile struct {
		Services map[string]struct {
			Command []string `yaml:"command"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(rendered, &composeFile); err != nil {
		t.Fatalf("the rendered compose file does not parse: %v", err)
	}
	want := composeFile.Services["daemon"].Command
	if len(want) == 0 {
		t.Fatal("the compose daemon service carries no command, so the equality check reads nothing")
	}

	m := mustBuild(t, goldenValues(t))
	got := m.Deployment.Spec.Template.Spec.Containers[0].Args
	if !slices.Equal(got, want) {
		t.Errorf("the pod's args = %q, want the compose daemon command %q", got, want)
	}

	// A spec with no credentials renders no command, and the pod passes none.
	spec.OMTokenFile, spec.OMConfigFile, spec.ForgeHost, spec.ForgeTokenFile = "", "", "", ""
	rendered, err = templates.RenderDaemonCompose(spec)
	if err != nil {
		t.Fatalf("RenderDaemonCompose without credentials: %v", err)
	}
	if err := yaml.Unmarshal(rendered, &composeFile); err != nil {
		t.Fatalf("the rendered compose file does not parse: %v", err)
	}
	if want := composeFile.Services["daemon"].Command; len(want) != 0 {
		t.Fatalf("the compose daemon service carries %q without credentials, want no command", want)
	}
	v := goldenValues(t)
	v.OMToken, v.ForgeHost = false, ""
	if got := mustBuild(t, v).Deployment.Spec.Template.Spec.Containers[0].Args; len(got) != 0 {
		t.Errorf("the pod's args are %q without credentials, want none", got)
	}

	const secret = "ghp_0123456789abcdefghijklmnopqrstuvwxyz"
	v = goldenValues(t)
	v.Env[awsRegionEnv] = secret
	_, err = Build(v)
	if err == nil {
		t.Fatal("Build with a secret-looking env value = a render, want a refusal")
	}
	if !strings.Contains(err.Error(), awsRegionEnv) {
		t.Errorf("Build refused with %q, want the key named", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Error("the refusal echoes the secret value, and a manifest never carries one")
	}
}

// liveEnv is the map the compose writer hands the pod as Values.Env: the
// daemon.env entries the pod keeps, with the live values where gt-70plvt records
// them. The kubeconfig and the clock are not here: the compose render sets those
// itself, as the pod does. The entries the pod drops are macOnlyEnv's.
func liveEnv() map[string]string {
	return map[string]string{
		doltPoolReadTimeoutEnv: "30s",
		doltServerHostEnv:      DoltHostName,
		doltServerPortEnv:      "3307",
		doltBackupRootEnv:      DoltBackupPath,
		awsRegionEnv:           "us-east-1",
	}
}

// macOnlyEnv is the daemon.env entries the Mac's container carries and the pod
// drops: the cloud directories under /Users/Shared/gt-cloud, which the host
// wrapper mounts and the pod does not. Values.Env refuses them.
func macOnlyEnv() map[string]string {
	return map[string]string{
		cloudReportsEnv:  "/Users/Shared/gt-cloud/reports",
		cloudReleasesEnv: "/Users/Shared/gt-cloud/releases",
		cloudOffEnv:      "/Users/Shared/gt-cloud/off",
	}
}

// liveDaemonEnv is the Mac's whole daemon.env: the entries the pod keeps and the
// entries it drops. The compose writer renders it as ComposeSpec.Env.
func liveDaemonEnv() map[string]string {
	env := liveEnv()
	maps.Copy(env, macOnlyEnv())
	return env
}

// liveComposeSpec is the live compose spec the checks render. It carries the
// Mac's daemon.env as Env and every client field the render derives a name from:
// KUBECONFIG, the clock, the config directory and HM_CONFIG.
func liveComposeSpec(t *testing.T, env map[string]string) templates.ComposeSpec {
	t.Helper()
	return templates.ComposeSpec{
		Project:       "gt-town",
		ContainerName: "gt-daemon",
		Image:         "gt-daemon:abc1234",
		TownRoot:      TownRootPath,
		StopGrace:     templates.MinimumStopGrace,
		DoltHost:      DoltHostName,
		Env:           maps.Clone(env),
		KubeconfigFiles: []string{
			TownRootPath + "/.runtime/container/kubeconfig.yaml",
			TownRootPath + "/.runtime/sbx-k8s/kubeconfig",
		},
		TimeZone:     PodTimeZone,
		HMConfigFile: filepath.Join(t.TempDir(), "hm-config.yaml"),
		// The config directory is what makes the compose render set
		// XDG_CONFIG_HOME, the render-owned name both services carry. No Secrets
		// are listed, so the render mounts the directory and reads no host file.
		ConfigDir: t.TempDir(),
	}
}

// composeDaemonEnv renders the spec and returns the daemon service's environment.
func composeDaemonEnv(t *testing.T, spec templates.ComposeSpec) map[string]string {
	t.Helper()
	rendered, err := templates.RenderDaemonCompose(spec)
	if err != nil {
		t.Fatalf("RenderDaemonCompose: %v", err)
	}
	var composeFile struct {
		Services map[string]struct {
			Environment map[string]string `yaml:"environment"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(rendered, &composeFile); err != nil {
		t.Fatalf("the rendered compose file does not parse: %v", err)
	}
	return composeFile.Services["daemon"].Environment
}

// liveEnvNames are every name the live compose daemon service carries, read from
// the rendered file, and every entry of the Mac's daemon.env. The compose body's
// fixed lines and the client names it derives come from the render itself, so a
// name added there needs a decision without a second list here.
func liveEnvNames(t *testing.T) []string {
	t.Helper()
	names := composeDaemonEnv(t, liveComposeSpec(t, liveDaemonEnv()))
	maps.Copy(names, liveDaemonEnv())
	return slices.Sorted(maps.Keys(names))
}

// podEnvMap indexes the container's environment by name.
func podEnvMap(pod Container) map[string]string {
	out := make(map[string]string, len(pod.Env))
	for _, e := range pod.Env {
		out[e.Name] = e.Value
	}
	return out
}

// envValuesNamed returns every value the container carries under name, in order,
// so a name the container sets twice shows as two values.
func envValuesNamed(pod Container, name string) []string {
	var out []string
	for _, e := range pod.Env {
		if e.Name == name {
			out = append(out, e.Value)
		}
	}
	return out
}

// TestForgejoAPIURLFollowsTheForgeHost holds the forge API root to the forge
// host in both render modes: with a ForgeHost the container carries the one
// entry the forge-reading children read, the host the git credential helper
// reads; with none it carries no FORGEJO_API_URL (gt-s0homy).
func TestForgejoAPIURLFollowsTheForgeHost(t *testing.T) {
	t.Parallel()

	for _, mode := range []struct {
		name   string
		values func(*testing.T) Values
	}{
		{"the live pod", goldenValues},
		{"a rehearsal", rehearsalValues},
	} {
		withHost := mode.values(t)
		if withHost.ForgeHost == "" {
			t.Fatalf("%s: the fixture carries no ForgeHost, so the check reads nothing", mode.name)
		}
		got := envValuesNamed(mustBuild(t, withHost).Deployment.Spec.Template.Spec.Containers[0], forgejoAPIURLEnv)
		if want := []string{"http://" + withHost.ForgeHost + "/api/v1"}; !slices.Equal(got, want) {
			t.Errorf("%s with ForgeHost %q: the pod's %s = %q, want exactly %q", mode.name, withHost.ForgeHost, forgejoAPIURLEnv, got, want)
		}

		noHost := mode.values(t)
		noHost.ForgeHost = ""
		if got := envValuesNamed(mustBuild(t, noHost).Deployment.Spec.Template.Spec.Containers[0], forgejoAPIURLEnv); len(got) != 0 {
			t.Errorf("%s with no ForgeHost carries %s = %q, want none", mode.name, forgejoAPIURLEnv, got)
		}
	}
}

// TestStorypointsEmbedURLNamesTheHostsOllama holds the render value the daemon
// container's STORYPOINTS_EMBED_URL carries to the Goal's address: the gateway
// name the live pod's hostAliases maps, on Ollama's default port (gt-mu7e87).
func TestStorypointsEmbedURLNamesTheHostsOllama(t *testing.T) {
	t.Parallel()

	if got, want := StorypointsEmbedURL, "http://"+DoltHostName+":11434"; got != want {
		t.Errorf("StorypointsEmbedURL = %q, want the host's Ollama %q", got, want)
	}
}

// TestStorypointsEmbedURLCarriesTheHostsOllama holds the endpoint to the pods
// that can reach it: the live pod, whose hostAliases maps the name, carries the
// render value once, while a rehearsal carries none and a live render with no
// gateway address carries none, since neither pod can look the name up
// (gt-mu7e87).
func TestStorypointsEmbedURLCarriesTheHostsOllama(t *testing.T) {
	t.Parallel()

	pod := mustBuild(t, goldenValues(t)).Deployment.Spec.Template.Spec.Containers[0]
	if got, want := envValuesNamed(pod, storypointsEmbedURLEnv), []string{StorypointsEmbedURL}; !slices.Equal(got, want) {
		t.Errorf("the live pod's %s = %q, want exactly %q", storypointsEmbedURLEnv, got, want)
	}

	for _, mode := range []struct {
		name   string
		values func(*testing.T) Values
	}{
		{"a rehearsal", rehearsalValues},
		{"a live render with no gateway address", liveValuesWithoutGateway},
	} {
		pod := mustBuild(t, mode.values(t)).Deployment.Spec.Template.Spec.Containers[0]
		if got := envValuesNamed(pod, storypointsEmbedURLEnv); len(got) != 0 {
			t.Errorf("%s carries %s = %q, want none: no hostAlias maps the name there, so the pod cannot look it up", mode.name, storypointsEmbedURLEnv, got)
		}
	}
}

// liveValuesWithoutGateway is a live render whose pod carries no hostAlias, so
// DoltHostName names nothing in it: it has no gateway address, and no proxy
// relays, which a render refuses without one (TestProxySidecars).
func liveValuesWithoutGateway(t *testing.T) Values {
	t.Helper()
	v := goldenValues(t)
	v.HostGatewayIP = ""
	v.ProxyImage = ""
	return v
}

// TestPodEnvDecisions holds the decision table to the live name set: every name
// the compose writer or daemon.env carries has exactly one decision, the golden
// records the decided pod environment, and a name with no decision is refused
// naming it rather than carried undecided.
func TestPodEnvDecisions(t *testing.T) {
	t.Parallel()

	for _, name := range liveEnvNames(t) {
		decision, ok := podEnvDecisions[name]
		if !ok {
			t.Errorf("the pod has no decision for %s, a name the compose service or daemon.env carries; record it as kept, set by the pod, or dropped with a reason", name)
			continue
		}
		kinds := 0
		if decision.keep {
			kinds++
		}
		if decision.value != "" {
			kinds++
		}
		if decision.drop != "" {
			kinds++
		}
		if kinds != 1 {
			t.Errorf("podEnvDecisions[%s] = %+v, want exactly one of keep, value or drop", name, decision)
		}
	}
	for name, reason := range composeOnlyEnv {
		if strings.TrimSpace(reason) == "" {
			t.Errorf("composeOnlyEnv[%s] names no reason, so the difference is dropped silently", name)
		}
	}

	// The zone is the live one: the 04:30 maintenance window reads local time.
	if PodTimeZone != "America/Chicago" {
		t.Errorf("PodTimeZone = %q, want the live container's America/Chicago", PodTimeZone)
	}
	if _, err := time.LoadLocation(PodTimeZone); err != nil {
		t.Errorf("PodTimeZone %q does not load as a zone: %v", PodTimeZone, err)
	}

	undecided := goldenValues(t)
	undecided.Env["SOME_UNDECIDED"] = "x"
	_, err := Build(undecided)
	if err == nil || !strings.Contains(err.Error(), "SOME_UNDECIDED") {
		t.Errorf("Build with an undecided env name = %v, want a refusal naming SOME_UNDECIDED", err)
	}

	v := goldenValues(t)
	v.Env = liveEnv()
	m := mustBuild(t, v)
	compareGolden(t, filepath.Join(packageDir(t), "testdata"), "pod-env.yaml",
		document(t, m.Deployment.Spec.Template.Spec.Containers[0].Env))
}

// TestPodEnvEqualsTheComposeEnv renders the live compose file with the pod's
// Values and holds the pod's environment equal to the compose service's after
// the names composeOnlyEnv drops: the pod keeps the same Dolt names and value
// for value, sets its own identity, and the four compose-only names plus the
// Mac kubeconfig and cloud paths are absent from the pod. Every difference is
// named, with its reason, in composeOnlyEnv or is a value the pod sets itself.
func TestPodEnvEqualsTheComposeEnv(t *testing.T) {
	t.Parallel()

	v := goldenValues(t)
	v.Env = liveEnv()
	composeFileEnv := composeDaemonEnv(t, liveComposeSpec(t, liveDaemonEnv()))
	composeEnv := maps.Clone(composeFileEnv)
	if len(composeEnv) == 0 {
		t.Fatal("the compose daemon service carries no environment, so the equality check reads nothing")
	}

	pod := mustBuild(t, v).Deployment.Spec.Template.Spec.Containers[0]
	podEnv := podEnvMap(pod)

	// The dropped names must be present in the compose environment and absent
	// from the pod's, so removing them below is not a check over nothing.
	for name := range composeOnlyEnv {
		if _, ok := composeEnv[name]; !ok {
			t.Fatalf("the compose service carries no %s, so the drop it is meant to prove reads nothing", name)
		}
		delete(composeEnv, name)
		if _, carried := podEnv[name]; carried {
			t.Errorf("the pod carries %s = %q, which the pod drops: %s", name, podEnv[name], composeOnlyEnv[name])
		}
	}

	// The pod's identity is not the compose service's: the container name is
	// the Deployment's, stable across restarts, and the supervisor is what the
	// entrypoint requires.
	for _, name := range []string{ContainerNameEnv, ContainerModeEnv} {
		want := podEnvDecisions[name].value
		if got, ok := podEnv[name]; !ok || got != want {
			t.Errorf("the pod's %s = %q (present %t), want the decided %q", name, got, ok, want)
		}
		delete(composeEnv, name)
		delete(podEnv, name)
	}

	// The forge API root is set from ForgeHost, and the compose file carries no
	// such name (the compose renderer is out of scope, gt-s0homy). The pod's value
	// is checked against the host it reads, then removed as a difference the
	// render sets itself.
	if got, want := podEnv[forgejoAPIURLEnv], "http://"+v.ForgeHost+"/api/v1"; got != want {
		t.Errorf("the pod's %s = %q, want %q: the forge-reading children read the host the git credential helper reads", forgejoAPIURLEnv, got, want)
	}
	delete(podEnv, forgejoAPIURLEnv)

	// The embedder endpoint is a value the render sets itself, and the compose
	// file carries no such name (the compose renderer is out of scope, gt-mu7e87).
	// The pod's value is checked, then removed as one more difference.
	if got, want := podEnv[storypointsEmbedURLEnv], StorypointsEmbedURL; got != want {
		t.Errorf("the pod's %s = %q, want %q: the retrain reads the host's Ollama", storypointsEmbedURLEnv, got, want)
	}
	delete(podEnv, storypointsEmbedURLEnv)

	switch got := composeFileEnv[ContainerNameEnv]; got {
	case "":
		t.Errorf("the compose service carries no %s, so the changed decision reads nothing", ContainerNameEnv)
	case Name:
		t.Errorf("the compose service's %s is the pod's %q, so the changed decision is not exercised", ContainerNameEnv, got)
	}

	if !maps.Equal(podEnv, composeEnv) {
		t.Errorf("the pod's environment and the compose daemon service's differ after the compose-only names %q: pod names %q, compose names %q",
			slices.Sorted(maps.Keys(composeOnlyEnv)), slices.Sorted(maps.Keys(podEnv)), slices.Sorted(maps.Keys(composeEnv)))
		for name, got := range podEnv {
			if want, ok := composeEnv[name]; ok && want != got {
				t.Errorf("env %s = %q in the pod, %q in the compose service", name, got, want)
			}
		}
		for name, want := range composeEnv {
			if _, ok := podEnv[name]; !ok {
				t.Errorf("env %s = %q in the compose service, absent from the pod", name, want)
			}
		}
	}
}

// townRootKubeconfigs reports every environment value that names a kubeconfig
// under the town root. The Mac writes .runtime/container/kubeconfig.yaml and
// .runtime/sbx-k8s/kubeconfig there; a pod carrying either path would send
// kubectl at a file and an API address that are not its own.
func townRootKubeconfigs(env []EnvVar) []string {
	var out []string
	for _, e := range env {
		for _, p := range strings.Split(e.Value, ":") {
			if !strings.HasPrefix(p, TownRootPath+"/") {
				continue
			}
			if strings.Contains(strings.ToLower(path.Base(p)), "kubeconfig") {
				out = append(out, e.Name+"="+e.Value)
			}
		}
	}
	return out
}

// TestPodKubeconfigIsNotATownRootFile holds the kubeconfig decision: a caller
// that hands the pod the Mac's two kubeconfig files is refused, naming the key,
// because the pod reaches the cluster through its service account and a dropped
// name is refused rather than discarded.
func TestPodKubeconfigIsNotATownRootFile(t *testing.T) {
	t.Parallel()

	v := goldenValues(t)
	v.Env[kubeconfigEnv] = TownRootPath + "/.runtime/container/kubeconfig.yaml:" +
		TownRootPath + "/.runtime/sbx-k8s/kubeconfig"
	if _, err := Build(v); err == nil || !strings.Contains(err.Error(), kubeconfigEnv) {
		t.Errorf("Build with the Mac's %s = %v, want a refusal naming the key", kubeconfigEnv, err)
	}
	// The check reports both files of the live value, so the empty result above
	// is not a check over nothing.
	if got := townRootKubeconfigs([]EnvVar{{Name: kubeconfigEnv, Value: v.Env[kubeconfigEnv]}}); len(got) != 2 {
		t.Errorf("townRootKubeconfigs reported %q for the live value, want both files named", got)
	}
}

// composeMount is one mount the live compose daemon carries beyond the town bind
// and the Secrets: its container path and the pod's answer. A row with a Volume
// answers the mount with a read-only mount of that volume's SubPath at Path, as
// the compose token mounts are; a row with no Volume names the Reason the pod
// carries no mount for it.
type composeMount struct {
	Name    string
	Path    string
	Volume  string
	SubPath string
	Reason  string
}

// composeMounts is the pod's answer to each mount the compose daemon adds
// (internal/templates/daemon_compose.go liveTokenMounts and
// daemon_compose_client.go liveClientMounts). TestEveryComposeMountHasAPodAnswer
// holds each row.
var composeMounts = []composeMount{
	{
		// The daemon-openshell Secret serves the sandbox seats' gateway calls from
		// the pod (gt-nr548n).
		Name: "openshell config", Path: manifestdata.LiveOpenShellConfigPath,
		Volume: openShellVolumeName,
	},
	{
		Name: "om config", Path: manifestdata.LiveOMConfigPath,
		Volume: TownStateClaim, SubPath: OMConfigSubPath,
	},
	{
		Name: "claude beads", Path: ClaudeBeadsRoot,
		Reason: "dropped for the pod: the reason is written in noClaudeBeadsComment",
	},
}

// podAnswerFinding returns what is wrong with the pod's answer to m against the
// rendered daemon mounts, or "" when the answer holds. An answered mount must be
// a read-only mount of its volume's subPath at the compose path; an unanswered
// one must name a reason. The finding names the mount.
func podAnswerFinding(m composeMount, rendered []VolumeMount) string {
	if m.Volume == "" {
		if m.Reason == "" {
			return fmt.Sprintf("the compose %s mount at %s has no pod row and no reason the pod has none", m.Name, m.Path)
		}
		return ""
	}
	got := volumeMountAt(rendered, m.Path)
	switch {
	case got == nil:
		return fmt.Sprintf("the compose %s mount at %s has no pod row: the pod mounts nothing there", m.Name, m.Path)
	case got.Name != m.Volume || got.SubPath != m.SubPath:
		return fmt.Sprintf("the pod's mount at %s carries volume %q subPath %q, want the compose %s mount's volume %q subPath %q", m.Path, got.Name, got.SubPath, m.Name, m.Volume, m.SubPath)
	case !got.ReadOnly:
		return fmt.Sprintf("the pod's mount for the compose %s mount at %s is writable; the compose mount is read-only", m.Name, m.Path)
	}
	return ""
}

// claudeBeadsFinding returns what is wrong with the claude beads root on the
// rendered Deployment, or "" when no container mounts it and the head comment
// names it. The drop is enforced by the absent mount; the comment only tells a
// reader of the manifest. A mount is a finding even with the comment present.
// The finding names the root.
func claudeBeadsFinding(d Deployment) string {
	for _, c := range d.Spec.Template.Spec.Containers {
		if volumeMountAt(c.VolumeMounts, ClaudeBeadsRoot) != nil {
			return fmt.Sprintf("the pod mounts %s, which the render drops: the pod has no claude beads database", ClaudeBeadsRoot)
		}
	}
	if !strings.Contains(d.headComment, ClaudeBeadsRoot) {
		return fmt.Sprintf("the pod mounts no %s and the Deployment's head comment names no %s", ClaudeBeadsRoot, ClaudeBeadsRoot)
	}
	return ""
}

// TestPodDoesNotReadStaleKubeconfigs holds the kubeconfig decision on the whole
// render, not only on the environment value: no env value, argument, mount path
// or subPath names the .runtime container or sbx-k8s directory, the two
// kubeconfig files the Mac writes with its own API addresses. The one reference
// the pod makes into .runtime/container is the om config's subPath, which carries
// no credential, so the test names it and holds it to that one path.
func TestPodDoesNotReadStaleKubeconfigs(t *testing.T) {
	t.Parallel()
	pod := mustBuild(t, goldenValues(t)).Deployment.Spec.Template.Spec
	staleDirs := []string{".runtime/container", ".runtime/sbx-k8s"}
	var refs []string
	scan := func(where, s string) {
		for _, dir := range staleDirs {
			if strings.Contains(s, dir) {
				refs = append(refs, where+" "+s)
			}
		}
	}
	for _, c := range pod.Containers {
		for _, e := range c.Env {
			if e.Name == kubeconfigEnv {
				t.Errorf("the pod sets %s, which names the Mac's kubeconfigs", kubeconfigEnv)
			}
			scan("env "+e.Name, e.Value)
		}
		for _, a := range c.Args {
			scan("argument", a)
		}
		for _, m := range c.VolumeMounts {
			scan("mount at", m.MountPath)
			if m.SubPath != "" {
				scan("subPath of "+m.MountPath, m.SubPath)
			}
		}
	}
	// The path is spelled out, not read from OMConfigSubPath: a constant the test
	// compares against cannot catch that constant moving into a stale directory.
	want := "subPath of " + manifestdata.LiveOMConfigPath + " .runtime/container/om-config.json"
	if len(refs) != 1 || refs[0] != want {
		t.Errorf("the render names %q under the stale directories, want only %q", refs, want)
	}
}

// TestEveryComposeMountHasAPodAnswer holds each mount the live compose daemon
// carries beyond the town bind and the Secrets to a pod answer: a render row at
// the compose path, or a named reason the pod has none. An entry with neither is
// refused, naming the mount.
func TestEveryComposeMountHasAPodAnswer(t *testing.T) {
	t.Parallel()
	rendered := mustBuild(t, goldenValues(t)).Deployment.Spec.Template.Spec.Containers[0].VolumeMounts

	names := make(map[string]bool, len(composeMounts))
	for _, m := range composeMounts {
		names[m.Name] = true
		if finding := podAnswerFinding(m, rendered); finding != "" {
			t.Error(finding)
		}
	}
	for _, want := range []string{"openshell config", "om config", "claude beads"} {
		if !names[want] {
			t.Errorf("composeMounts has no %q entry, though the compose daemon mounts it", want)
		}
	}

	neither := composeMount{Name: "an unanswered mount", Path: "/run/gt/xdg/unanswered"}
	if got := podAnswerFinding(neither, rendered); !strings.Contains(got, "an unanswered mount") {
		t.Errorf("podAnswerFinding on an entry with neither a row nor a reason = %q, want a finding naming it", got)
	}
	absent := composeMount{Name: "an om config the pod does not mount", Path: manifestdata.LiveOMConfigPath, Volume: TownStateClaim, SubPath: OMConfigSubPath}
	if got := podAnswerFinding(absent, nil); !strings.Contains(got, "an om config the pod does not mount") {
		t.Errorf("podAnswerFinding on a row the render does not carry = %q, want a finding naming it", got)
	}
	wrongSubPath := composeMount{Name: "an om config at the wrong subPath", Path: manifestdata.LiveOMConfigPath, Volume: TownStateClaim, SubPath: "elsewhere/om-config.json"}
	if got := podAnswerFinding(wrongSubPath, rendered); !strings.Contains(got, "an om config at the wrong subPath") {
		t.Errorf("podAnswerFinding on a render with another subPath = %q, want a finding naming it", got)
	}
	writable := append([]VolumeMount(nil), rendered...)
	if m := volumeMountAt(writable, manifestdata.LiveOMConfigPath); m != nil {
		m.ReadOnly = false
	}
	var om composeMount
	for _, m := range composeMounts {
		if m.Name == "om config" {
			om = m
		}
	}
	if got := podAnswerFinding(om, writable); !strings.Contains(got, "is writable") {
		t.Errorf("podAnswerFinding on a writable om config mount = %q, want a finding saying it is writable", got)
	}
}

// TestOMConfigComesFromThePrivateTownStateRow holds the om config's source: the
// file sits under the .runtime/container row, which is daemon-owned and Private,
// so the town-state volume carries it and the copy keeps the mode the daemon
// wrote it with. A non-Private row would lose that mode on the copy. The
// config's own mode is set by the compose writer, not by this row.
func TestOMConfigComesFromThePrivateTownStateRow(t *testing.T) {
	t.Parallel()
	manifest := (*manifestdata.Manifest)(townstate.Default())
	var covering *manifestdata.Entry
	for i := range manifest.Entries {
		e := &manifest.Entries[i]
		if OMConfigSubPath == e.Path || strings.HasPrefix(OMConfigSubPath, e.Path+"/") {
			covering = e
		}
	}
	if covering == nil {
		t.Fatalf("no manifest row covers %s, so the town-state volume does not carry the om config", OMConfigSubPath)
	}
	if covering.Path != ".runtime/container" || covering.Owner != manifestdata.OwnerDaemon || !covering.Private {
		t.Errorf("the row covering %s is %+v, want the daemon-owned Private .runtime/container row", OMConfigSubPath, *covering)
	}
}

// TestClaudeBeadsDirIsMountedOrDropped holds the claude beads decision: the pod
// mounts nothing at the host's ~/.claude/.beads, and the Deployment names the
// root. A mount in any container is refused, naming the root, even when the
// comment is present; so is a render that names the root nowhere.
func TestClaudeBeadsDirIsMountedOrDropped(t *testing.T) {
	t.Parallel()
	dropped := mustBuild(t, goldenValues(t)).Deployment
	if finding := claudeBeadsFinding(dropped); finding != "" {
		t.Error(finding)
	}
	if !bytes.Contains(document(t, dropped), []byte(ClaudeBeadsRoot)) {
		t.Errorf("the rendered Deployment does not name %s, so the drop is unexplained", ClaudeBeadsRoot)
	}

	mounted := mustBuild(t, goldenValues(t)).Deployment
	c := &mounted.Spec.Template.Spec.Containers[0]
	c.VolumeMounts = append(c.VolumeMounts, VolumeMount{Name: "claude-beads", MountPath: ClaudeBeadsRoot})
	if finding := claudeBeadsFinding(mounted); !strings.Contains(finding, ClaudeBeadsRoot) {
		t.Errorf("claudeBeadsFinding on a render that mounts %s = %q, want a finding naming it", ClaudeBeadsRoot, finding)
	}

	neither := mustBuild(t, goldenValues(t)).Deployment
	neither.headComment = ""
	if finding := claudeBeadsFinding(neither); !strings.Contains(finding, ClaudeBeadsRoot) {
		t.Errorf("claudeBeadsFinding on a render with neither a mount nor the comment = %q, want a finding naming %s", finding, ClaudeBeadsRoot)
	}
}

// openShellWantPaths is the openshell config tree's eleven files, each key mapped
// to the nested path the pod mounts it at. It is written out here, not read from
// openShellKeys, so a key that drifts from its path fails against this table.
var openShellWantPaths = map[string]string{
	"gateway.toml":                       "gateway.toml",
	"active_gateway":                     "active_gateway",
	"gateways__k8s__metadata.json":       "gateways/k8s/metadata.json",
	"gateways__k8s__last_sandbox":        "gateways/k8s/last_sandbox",
	"gateways__k8s__mtls__ca.crt":        "gateways/k8s/mtls/ca.crt",
	"gateways__k8s__mtls__tls.crt":       "gateways/k8s/mtls/tls.crt",
	"gateways__k8s__mtls__tls.key":       "gateways/k8s/mtls/tls.key",
	"gateways__openshell__metadata.json": "gateways/openshell/metadata.json",
	"gateways__openshell__mtls__ca.crt":  "gateways/openshell/mtls/ca.crt",
	"gateways__openshell__mtls__tls.crt": "gateways/openshell/mtls/tls.crt",
	"gateways__openshell__mtls__tls.key": "gateways/openshell/mtls/tls.key",
}

// openShellSecretFor returns the daemon-openshell Secret m renders, failing the
// test when there is none.
func openShellSecretFor(t *testing.T, m Manifests) Secret {
	t.Helper()
	for _, s := range m.Secrets {
		if s.Metadata.Name == "daemon-openshell" {
			return s
		}
	}
	t.Fatal("the render writes no daemon-openshell Secret")
	return Secret{}
}

// TestOpenShellSecretHasOneKeyPerFile holds the Secret's shape: one key per file
// of the openshell tree, no key holds a slash, and every key is the file's nested
// path with each folder separator written as a double underscore (gt-nr548n).
func TestOpenShellSecretHasOneKeyPerFile(t *testing.T) {
	t.Parallel()
	s := openShellSecretFor(t, mustBuild(t, goldenValues(t)))
	if len(s.StringData) != len(openShellWantPaths) {
		t.Errorf("the daemon-openshell Secret has %d keys, want %d, one per file", len(s.StringData), len(openShellWantPaths))
	}
	for key := range s.StringData {
		if strings.Contains(key, "/") {
			t.Errorf("the daemon-openshell key %q holds a slash; a Secret key cannot", key)
		}
		want, ok := openShellWantPaths[key]
		if !ok {
			t.Errorf("the daemon-openshell Secret has key %q, which names no file of the openshell tree", key)
			continue
		}
		if got := strings.ReplaceAll(key, "__", "/"); got != want {
			t.Errorf("key %q maps to %q, want %q", key, got, want)
		}
	}
}

// TestOpenShellVolumeMapsEveryKeyAndIsPrivate holds the volume: exactly one item
// per key, each item mapping its key to the nested path, and defaultMode 0400 so
// the tls.key files are private in the pod.
func TestOpenShellVolumeMapsEveryKeyAndIsPrivate(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues(t))
	var vol *Volume
	for i := range m.Deployment.Spec.Template.Spec.Volumes {
		if v := &m.Deployment.Spec.Template.Spec.Volumes[i]; v.Name == "daemon-openshell" {
			vol = v
		}
	}
	if vol == nil || vol.Secret == nil {
		t.Fatal("the pod has no daemon-openshell Secret volume")
	}
	if vol.Secret.SecretName != "daemon-openshell" {
		t.Errorf("the volume reads Secret %q, want daemon-openshell", vol.Secret.SecretName)
	}
	if vol.Secret.DefaultMode == nil || *vol.Secret.DefaultMode != 0o400 {
		t.Errorf("the volume's defaultMode = %v, want 0400", vol.Secret.DefaultMode)
	}
	if len(vol.Secret.Items) != len(openShellWantPaths) {
		t.Errorf("the volume has %d items, want %d, one per key", len(vol.Secret.Items), len(openShellWantPaths))
	}
	for _, item := range vol.Secret.Items {
		if want := openShellWantPaths[item.Key]; want == "" || item.Path != want {
			t.Errorf("item %q maps to %q, want %q", item.Key, item.Path, want)
		}
	}
}

// TestOpenShellMountIsReadOnlyAtConfigHome holds the mount: the openshell config
// is mounted read-only at the exact path beneath XDG_CONFIG_HOME, and that env
// value names the mount's parent, so the daemon's openshell finds its gateways
// there (gt-nr548n).
func TestOpenShellMountIsReadOnlyAtConfigHome(t *testing.T) {
	t.Parallel()
	pod := mustBuild(t, goldenValues(t)).Deployment.Spec.Template.Spec
	const mountAt = "/run/gt/xdg/openshell"
	c := pod.Containers[0]
	m := volumeMountAt(c.VolumeMounts, mountAt)
	if m == nil {
		t.Fatalf("the daemon container mounts nothing at %s", mountAt)
	}
	if m.Name != "daemon-openshell" || m.SubPath != "" {
		t.Errorf("the mount at %s carries volume %q subPath %q, want the daemon-openshell volume and no subPath", mountAt, m.Name, m.SubPath)
	}
	if !m.ReadOnly {
		t.Errorf("the mount at %s is writable, want read-only", mountAt)
	}
	var configHome string
	for _, e := range c.Env {
		if e.Name == ConfigHomeEnv {
			configHome = e.Value
		}
	}
	if path.Dir(mountAt) != configHome {
		t.Errorf("%s = %q, want the openshell mount's parent %q", ConfigHomeEnv, configHome, path.Dir(mountAt))
	}
}

// TestOpenShellIsAbsentFromRehearsal holds the rehearsal's credential allowlist:
// a rehearsal renders neither the openshell Secret, its volume nor its mount.
func TestOpenShellIsAbsentFromRehearsal(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, rehearsalValues(t))
	for _, s := range m.Secrets {
		if s.Metadata.Name == "daemon-openshell" {
			t.Errorf("the rehearsal renders the daemon-openshell Secret, which it must not carry")
		}
	}
	for _, v := range m.Deployment.Spec.Template.Spec.Volumes {
		if v.Name == "daemon-openshell" {
			t.Errorf("the rehearsal renders the daemon-openshell volume")
		}
	}
	if volumeMountAt(m.Deployment.Spec.Template.Spec.Containers[0].VolumeMounts, "/run/gt/xdg/openshell") != nil {
		t.Errorf("the rehearsal mounts the openshell config")
	}
}

// openShellModeFinding returns what is wrong with a Secret volume's mode under an
// image whose final stage carries users and a pod whose security context is sc,
// or "" when the daemon can read the volume. The files are root-owned, so a
// non-root daemon reads them only through group read on an fsGroup, or world
// read; an fsGroup alone does not admit a 0400 file.
func openShellModeFinding(mode int32, users []string, sc *PodSecurityContext) string {
	if len(users) == 0 {
		return ""
	}
	if (sc != nil && sc.FSGroup != nil && mode&0o040 != 0) || mode&0o004 != 0 {
		return ""
	}
	return fmt.Sprintf("the daemon image's final stage carries %q, so the daemon pod does not run as root; a non-root daemon cannot read a root-owned %04o Secret; set fsGroup and 0440, or keep root", users, mode)
}

// TestOpenShellModeFitsTheImageUser ties the openshell volume's mode to the user
// the daemon image runs as. The image's final stage is read the way
// TestHelperRunsAsTheDaemonImageDoes reads it: a USER there makes the pod a
// non-root daemon, which cannot read the root-owned 0400 files (gt-nr548n).
func TestOpenShellModeFitsTheImageUser(t *testing.T) {
	t.Parallel()
	path := filepath.Join(packageDir(t), "..", "..", "daemon", "Dockerfile")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	pod := mustBuild(t, goldenValues(t)).Deployment.Spec.Template.Spec
	var vol *Volume
	for i := range pod.Volumes {
		if v := &pod.Volumes[i]; v.Name == "daemon-openshell" {
			vol = v
		}
	}
	if vol == nil || vol.Secret == nil || vol.Secret.DefaultMode == nil {
		t.Fatal("the pod has no daemon-openshell Secret volume with a defaultMode")
	}
	if finding := openShellModeFinding(*vol.Secret.DefaultMode, userInstructions(string(data)), pod.SecurityContext); finding != "" {
		t.Error(finding)
	}
}

// TestOpenShellModeFindingRefusesARootOnlyFileUnderAUser holds each row of the
// mode check: a USER with a file the user cannot read is named, and each way out
// (keeping root, or group read through an fsGroup) passes.
func TestOpenShellModeFindingRefusesARootOnlyFileUnderAUser(t *testing.T) {
	t.Parallel()
	user := []string{"USER agent"}
	gid := int64(1000)
	withFSGroup := &PodSecurityContext{FSGroup: &gid}
	for _, tc := range []struct {
		name  string
		mode  int32
		users []string
		sc    *PodSecurityContext
		want  string
	}{
		{name: "root keeps the 0400 files", mode: 0o400},
		{name: "a USER with 0400", mode: 0o400, users: user, want: "cannot read a root-owned 0400 Secret"},
		{name: "a USER with 0400 and an fsGroup", mode: 0o400, users: user, sc: withFSGroup, want: "cannot read a root-owned 0400 Secret"},
		{name: "a USER with 0440 and no fsGroup", mode: 0o440, users: user, want: "cannot read a root-owned 0440 Secret"},
		{name: "a USER with 0440 and an fsGroup", mode: 0o440, users: user, sc: withFSGroup},
		{name: "a USER with world read", mode: 0o444, users: user},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := openShellModeFinding(tc.mode, tc.users, tc.sc)
			if tc.want == "" && got != "" {
				t.Errorf("openShellModeFinding = %q, want no finding", got)
			}
			if tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("openShellModeFinding = %q, want a finding containing %q", got, tc.want)
			}
		})
	}
}

// TestSecretEntryNamedOpenShellIsRefused holds the volume-name collision: a
// listed Secret file named openshell would take the openshell volume's name, so
// the render refuses it, naming the entry.
func TestSecretEntryNamedOpenShellIsRefused(t *testing.T) {
	t.Parallel()
	v := goldenValues(t)
	v.Secrets = append(v.Secrets, manifestdata.SecretFile{Name: "openshell", Consumer: "a test", Mode: "0600"})
	if _, err := Build(v); err == nil || !strings.Contains(err.Error(), `"openshell"`) {
		t.Errorf("Build with a Secret file named openshell = %v, want a refusal naming it", err)
	}
}

// TestPodEnvConstantsMatchConfig holds the names and value the pod sets to
// internal/config's declarations: the entrypoint and DetectSelf read those, so
// a drift here starts the pod in no mode or records no owner id. The import rule
// (imports_test.go) reads only non-test files, so this test imports internal/config
// and compares the exported constants rather than their source text.
func TestPodEnvConstantsMatchConfig(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		configValue string
		ourValue    string
	}{
		{"SupervisorContainer", config.SupervisorContainer, SupervisorContainer},
		{"ContainerModeEnv", config.ContainerModeEnv, ContainerModeEnv},
		{"ContainerNameEnv", config.ContainerNameEnv, ContainerNameEnv},
		{"TakeoverEnv", config.TakeoverEnv, TakeoverEnv},
	} {
		if tc.configValue != tc.ourValue {
			t.Errorf("internal/config %s = %q, but the renderer uses %q", tc.name, tc.configValue, tc.ourValue)
		}
	}
}

// TestPodSetsContainerModeAndAStableOwnerName holds the pod's start: `gt daemon
// container-entrypoint` refuses to start anything unless GT_DAEMON_SUPERVISOR
// is "container" (internal/cmd/daemon_container_entrypoint.go,
// runContainerEntrypoint), and daemon.DetectSelf refuses container mode with no
// GT_DAEMON_CONTAINER_NAME, never guessing an owner id (internal/daemon/
// daemon.go, DetectSelf). The name is the Deployment's, so it is the same owner
// after a restart under Recreate with one replica.
//
// The startup owner probe cannot ask an engine in a pod: containerOwnerRunning
// reads templates.ContainerJobState, an unreachable engine is an error,
// known=false, and CheckTakeover refuses on unknown rather than reading it as
// stopped (internal/daemon/startup_guard.go, internal/daemon/takeover.go). The
// pod's own restart passes only because the recorded owner equals Self, which
// is {container, GT_DAEMON_CONTAINER_NAME}; a recorded Docker container owner
// stays refused in the pod. podEnvDecisions drops GT_DAEMON_TAKEOVER, so the pod
// has no takeover switch; only the operator's `--takeover` start on the Mac,
// which the compose file passes GT_DAEMON_TAKEOVER through for, proves that
// owner stopped (gt-wgr6ck).
func TestPodSetsContainerModeAndAStableOwnerName(t *testing.T) {
	t.Parallel()

	first := mustBuild(t, goldenValues(t))
	second := mustBuild(t, goldenValues(t))
	podFirst := podEnvMap(first.Deployment.Spec.Template.Spec.Containers[0])

	if got := podFirst[ContainerModeEnv]; got != SupervisorContainer {
		t.Errorf("the pod's %s = %q, want %q; the entrypoint starts nothing without it", ContainerModeEnv, got, SupervisorContainer)
	}
	name, ok := podFirst[ContainerNameEnv]
	if !ok || name == "" {
		t.Fatalf("the pod carries no %s = %q; DetectSelf refuses container mode without it", ContainerNameEnv, name)
	}
	if name != Name || first.Deployment.Metadata.Name != Name {
		t.Errorf("the pod's %s = %q and the Deployment is %q, want both %q: the owner id must survive a restart", ContainerNameEnv, name, first.Deployment.Metadata.Name, Name)
	}
	if got := podEnvMap(second.Deployment.Spec.Template.Spec.Containers[0])[ContainerNameEnv]; got != name {
		t.Errorf("a second render names the owner %q, the first %q: the owner id must be stable", got, name)
	}
}

// TestLooksLikeSecretMatchesConfig holds the renderer's copy of the rule to
// config.LooksLikeSecret, which the import rule keeps it from calling.
func TestLooksLikeSecretMatchesConfig(t *testing.T) {
	t.Parallel()
	tests := []struct{ key, value string }{
		{"ANTHROPIC_AUTH_TOKEN", "sk-ant-0123456789abcdef"},
		{"FORGEJO_TOKEN", "ghp_0123456789abcdefghijklmnopqrstuvwxyz"},
		{"AWS_ACCESS_KEY_ID", "AKIAIOSFODNN7EXAMPLE"},
		{"AWS_SESSION_TOKEN", "ASIAIOSFODNN7EXAMPLE"},
		{"SOME_PATH", "/Users/sloan/.config/gt/forgejo-landing.env"},
		{"SOME_URL", "https://forgejo.example:3000/owner/repo"},
		{"SOME_REFERENCE", "${DEEPSEEK_API_KEY}"},
		{"SOME_NUMBER", "12345678901234567890"},
		{"SOME_SHORT_SECRET", "short"},
		{"TZ", "America/Chicago"},
		{"GIT_EMAIL", "gt@gastown.local"},
		{"SOME_TOKEN", "project-gastown-2026-11-08"},
		{"SOME_VALUE", "0123456789abcdef"},
		{"NORMAL", "a value with spaces in it"},
	}
	for _, tc := range tests {
		if got, want := looksLikeSecret(tc.key, tc.value), config.LooksLikeSecret(tc.key, tc.value); got != want {
			t.Errorf("looksLikeSecret(%q, %q) = %t, want config.LooksLikeSecret's %t", tc.key, tc.value, got, want)
		}
	}
}

// TestForgeHostMatchesConfigPattern holds the renderer's host check to
// config.ForgeHostPattern, which the entrypoint and the compose render read.
func TestForgeHostMatchesConfigPattern(t *testing.T) {
	t.Parallel()
	hosts := []string{
		"forgejo:3000", "forgejo.example:3000", "Forgejo:80", "f:1",
		"forgejo", "forgejo:0", "forgejo:70000", "https://forgejo:3000",
		"-forgejo:3000", "forgejo:3000/path", "forgejo:27a", "forgejo:",
	}
	for _, host := range hosts {
		m := config.ForgeHostPattern.FindStringSubmatch(host)
		configOK := m != nil
		if configOK {
			port, err := strconv.Atoi(m[1])
			configOK = err == nil && port >= 1 && port <= 65535
		}
		if got := validForgeHost(host) == nil; got != configOK {
			t.Errorf("validForgeHost(%q) = %t, want config.ForgeHostPattern's %t", host, got, configOK)
		}
	}
}

// goldenRecorder collects the failures compareGolden reports, so a test can
// observe them instead of failing.
type goldenRecorder struct {
	messages []string
}

func (r *goldenRecorder) Helper() {}

func (r *goldenRecorder) Error(args ...any) {
	r.messages = append(r.messages, fmt.Sprint(args...))
}

func (r *goldenRecorder) Errorf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

func (r *goldenRecorder) Fatalf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

// ledgerReaderName is the manifest entry of the cloud ledger reader's DSN file.
const ledgerReaderName = "ledger-reader.dsn"

// TestRenderCarriesTheLedgerReaderSecret holds the reader's DSN through the
// Secrets loop (gt-nlf1i6): a Secret for the entry that holds only its
// placeholder, a read-only mount at the path the cloud settings name, and that
// path resolved by the settings to the Postgres source. With the entry not
// listed, neither the Secret nor the mount is rendered.
func TestRenderCarriesTheLedgerReaderSecret(t *testing.T) {
	t.Parallel()
	const dsnPath = manifestdata.LiveConfigDirPath + "/" + ledgerReaderName

	v := goldenValues(t)
	m := mustBuild(t, v)
	secretName := SecretNamePrefix + ledgerReaderName
	var s *Secret
	for i := range m.Secrets {
		if m.Secrets[i].Metadata.Name == secretName {
			s = &m.Secrets[i]
		}
	}
	if s == nil {
		t.Fatalf("the render writes no Secret %s for the ledger reader", secretName)
	}
	if len(s.StringData) != 1 || s.StringData[ledgerReaderName] != "" {
		t.Errorf("Secret %s holds %v, want only the empty placeholder for %s", secretName, s.StringData, ledgerReaderName)
	}

	pod := m.Deployment.Spec.Template.Spec
	vol := volumeNamed(pod.Volumes, secretVolumeName(ledgerReaderName))
	switch {
	case vol == nil || vol.Secret == nil:
		t.Fatal("the pod has no Secret volume for the ledger reader")
	case vol.Secret.SecretName != secretName:
		t.Errorf("the ledger reader volume reads Secret %q, want %q", vol.Secret.SecretName, secretName)
	case vol.Secret.DefaultMode == nil || *vol.Secret.DefaultMode != 0o600:
		t.Errorf("the ledger reader volume's defaultMode = %v, want 0600 so the reader's mode check passes", vol.Secret.DefaultMode)
	}
	mnt := volumeMountAt(pod.Containers[0].VolumeMounts, dsnPath)
	switch {
	case mnt == nil:
		t.Fatalf("the daemon container mounts nothing at %s", dsnPath)
	case mnt.Name != secretVolumeName(ledgerReaderName) || mnt.SubPath != ledgerReaderName:
		t.Errorf("the mount at %s carries volume %q subPath %q, want the ledger reader's volume and subPath", dsnPath, mnt.Name, mnt.SubPath)
	case !mnt.ReadOnly:
		t.Errorf("the mount at %s is writable, want read-only", dsnPath)
	}

	ts := config.TownSettings{Cloud: &config.CloudConfig{LedgerDSNFile: dsnPath}}
	if got := ts.ResolveCloud(func(string) string { return "" }); !got.Postgres || got.DSNFile != dsnPath {
		t.Errorf("the pod's cloud settings resolve to %+v, want the Postgres source reading %s", got, dsnPath)
	}

	// Unlisted, the entry renders no Secret and no mount.
	without := goldenValues(t)
	without.Secrets = slices.DeleteFunc(without.Secrets, func(f manifestdata.SecretFile) bool { return f.Name == ledgerReaderName })
	m2 := mustBuild(t, without)
	for _, sec := range m2.Secrets {
		if sec.Metadata.Name == secretName {
			t.Errorf("a render without the entry still writes Secret %s", secretName)
		}
	}
	if mnt := volumeMountAt(m2.Deployment.Spec.Template.Spec.Containers[0].VolumeMounts, dsnPath); mnt != nil {
		t.Errorf("a render without the entry still mounts %s", dsnPath)
	}
}

// TestSecretVolumeModes holds secretVolume to the mode each entry's manifest
// records: no entry is narrowed, so an owner-read 0400 stays 0400 and a 0600
// stays 0600, whatever the file's name (gt-0oyfpa).
func TestSecretVolumeModes(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, mode string
		want       int32
	}{
		{"ledger.env", "0600", 0o600},
		{"ledger.env", "0400", 0o400},
		{registryTokenFile, "0600", 0o600},
	}
	for _, row := range rows {
		t.Run(row.name+" at "+row.mode, func(t *testing.T) {
			t.Parallel()
			vol, err := secretVolume(manifestdata.SecretFile{Name: row.name, Mode: row.mode})
			if err != nil {
				t.Fatalf("secretVolume(%q, %s) refused: %v", row.name, row.mode, err)
			}
			if vol.Secret == nil || vol.Secret.DefaultMode == nil {
				t.Fatalf("secretVolume(%q, %s) has no Secret volume with a defaultMode", row.name, row.mode)
			}
			if got := *vol.Secret.DefaultMode; got != row.want {
				t.Errorf("secretVolume(%q, %s) defaultMode = %04o, want %04o", row.name, row.mode, got, row.want)
			}
		})
	}
}

// TestSecretVolumesCarryTheirManifestMode holds every Secret volume the loop
// renders to its entry's manifest mode as the defaultMode. The reader refuses a
// file readable by group or others, so a volume left at the Kubernetes default
// 0644 would fail the cloud step closed (gt-nlf1i6).
func TestSecretVolumesCarryTheirManifestMode(t *testing.T) {
	t.Parallel()
	v := goldenValues(t)
	pod := mustBuild(t, v).Deployment.Spec.Template.Spec
	for _, file := range v.Secrets {
		vol := volumeNamed(pod.Volumes, secretVolumeName(file.Name))
		if vol == nil || vol.Secret == nil || vol.Secret.DefaultMode == nil {
			t.Errorf("entry %q has no Secret volume with a defaultMode", file.Name)
			continue
		}
		want, err := strconv.ParseInt(file.Mode, 8, 32)
		if err != nil {
			t.Fatalf("entry %q mode %q does not parse as octal: %v", file.Name, file.Mode, err)
		}
		if got := *vol.Secret.DefaultMode; int64(got) != want {
			t.Errorf("entry %q volume defaultMode = %o, want %04o", file.Name, got, want)
		}
	}
}

// TestDaemonHoldsNoRegistryToken holds the daemon pod to no write-capable
// registry token: the shipped manifest records forgejo-registry.env as unclaimed,
// with the search that found no reader, so the render carries no volume, mount
// or Secret for it (gt-3mvtyk).
func TestDaemonHoldsNoRegistryToken(t *testing.T) {
	t.Parallel()
	assertNoRegistryToken(t, mustBuild(t, goldenValues(t)))

	data, err := os.ReadFile(filepath.Join(packageDir(t), "..", "..", "daemon", "secrets.yaml"))
	if err != nil {
		t.Fatalf("reading the secrets manifest: %v", err)
	}
	manifest, err := templates.ParseSecretsManifest(data)
	if err != nil {
		t.Fatalf("parsing the secrets manifest: %v", err)
	}
	if filesHold(manifest.Files, registryTokenFile) {
		t.Errorf("the secrets manifest still lists %s under files, so the render mounts it", registryTokenFile)
	}
	var recorded *templates.UnclaimedSecret
	for i := range manifest.Unclaimed {
		if manifest.Unclaimed[i].Name == registryTokenFile {
			recorded = &manifest.Unclaimed[i]
		}
	}
	if recorded == nil {
		t.Fatalf("the secrets manifest does not record %s under unclaimed", registryTokenFile)
	}
	if strings.TrimSpace(recorded.Search) == "" {
		t.Errorf("the unclaimed entry for %s has no search, so nothing records why no daemon code reads it", registryTokenFile)
	}
}

// registryTokenFile is the registry bot's token entry, by the name the shipped
// manifest gives it. The daemon pod never mounts it, so the tests hold the name
// here rather than in a production constant.
const registryTokenFile = "forgejo-registry.env"

// registryTokenPath is where the daemon pod would mount the registry bot's token:
// the XDG config directory every Secrets entry lands in (gt-h53ixs).
const registryTokenPath = manifestdata.LiveConfigDirPath + "/" + registryTokenFile

// assertNoRegistryToken fails when m mounts or writes the registry bot's token.
func assertNoRegistryToken(t *testing.T, m Manifests) {
	t.Helper()
	pod := m.Deployment.Spec.Template.Spec
	if got := volumeSecret(pod.Volumes, secretVolumeName(registryTokenFile)); got != "" {
		t.Errorf("the pod carries the volume %s for the Secret %q, want no registry token volume", secretVolumeName(registryTokenFile), got)
	}
	for _, mount := range pod.Containers[0].VolumeMounts {
		if mount.MountPath == registryTokenPath || mount.SubPath == registryTokenFile {
			t.Errorf("the daemon mounts the registry token at %s (subPath %q)", mount.MountPath, mount.SubPath)
		}
	}
	if slices.Contains(secretNames(m.Secrets), SecretNamePrefix+registryTokenFile) {
		t.Errorf("the render writes the Secret %q, want none", SecretNamePrefix+registryTokenFile)
	}
}

// filesHold reports whether files names the secret file name.
func filesHold(files []templates.SecretFile, name string) bool {
	return slices.ContainsFunc(files, func(f templates.SecretFile) bool { return f.Name == name })
}

// TestSecretModeRefusalSeparatesTheEntryFromTheReason holds the wording of a
// Secret entry's mode refusal: the index and name are followed by a colon before
// the reason, as the other Secret refusals are written (gt-4si2b0).
func TestSecretModeRefusalSeparatesTheEntryFromTheReason(t *testing.T) {
	t.Parallel()
	v := goldenValues(t)
	v.Secrets[0].Mode = "0644"
	_, err := Build(v)
	want := fmt.Sprintf(`Values.Secrets[0] %q: mode "0644" is not`, v.Secrets[0].Name)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Build refused with %v, want the refusal to read %q", err, want)
	}
}

// TestSecretVolumesFitTheImageUser holds every Secret volume the loop renders to
// the user the daemon image runs as, as TestOpenShellModeFitsTheImageUser holds
// the openshell volume. An entry's manifest mode is root-only, so a USER in the
// image would leave the daemon unable to read it (gt-4si2b0).
func TestSecretVolumesFitTheImageUser(t *testing.T) {
	t.Parallel()
	path := filepath.Join(packageDir(t), "..", "..", "daemon", "Dockerfile")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	v := goldenValues(t)
	spec := mustBuild(t, v).Deployment.Spec.Template.Spec
	users := userInstructions(string(data))
	for _, file := range v.Secrets {
		vol := volumeNamed(spec.Volumes, secretVolumeName(file.Name))
		if vol == nil || vol.Secret == nil || vol.Secret.DefaultMode == nil {
			t.Errorf("entry %q has no Secret volume with a defaultMode", file.Name)
			continue
		}
		if finding := openShellModeFinding(*vol.Secret.DefaultMode, users, spec.SecurityContext); finding != "" {
			t.Errorf("entry %q: %s", file.Name, finding)
		}
	}
}

// volumeNamed returns the pod volume named name, or nil.
func volumeNamed(volumes []Volume, name string) *Volume {
	for i := range volumes {
		if volumes[i].Name == name {
			return &volumes[i]
		}
	}
	return nil
}
