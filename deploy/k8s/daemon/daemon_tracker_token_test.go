package daemon

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testDaemonTrackerTokenSecret is the daemon's token Secret name the tests render.
const testDaemonTrackerTokenSecret = "town-tracker-token"

// TestDaemonTrackerTokenCarriesTheTokenFile holds the daemon and the dashboard, the two
// containers that carry TRACKER_URL, to the token file, mount, Secret and copy.
func TestDaemonTrackerTokenCarriesTheTokenFile(t *testing.T) {
	t.Parallel()
	dash := dashboardValues(t)
	dash.Tracker, dash.TrackerDSNSecret = true, "town-tracker-dsn"
	dash.DaemonTrackerTokenSecret = testDaemonTrackerTokenSecret
	v := trackerValues(t)
	v.DaemonTrackerTokenSecret = testDaemonTrackerTokenSecret
	built := mustBuild(t, v)
	if !slices.Contains(built.SecretNamesRole.Rules[0].ResourceNames, testDaemonTrackerTokenSecret) {
		t.Errorf("the Secret-names Role is %+v, want %q among its names", built.SecretNamesRole, testDaemonTrackerTokenSecret)
	}
	pods := map[string]PodSpec{
		"the daemon":    built.Deployment.Spec.Template.Spec,
		"the dashboard": mustBuild(t, dash).DashboardDeployment.Spec.Template.Spec,
	}
	for name, pod := range pods {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctr := pod.Containers[0]
			if got := envValuesNamed(ctr, TrackerURLEnv); !slices.Equal(got, []string{trackerURL()}) {
				t.Fatalf("%s = %q, want the tracker URL", TrackerURLEnv, got)
			}
			if got := envValuesNamed(ctr, TrackerTokenFileEnv); !slices.Equal(got, []string{daemonTrackerPath}) {
				t.Errorf("%s = %q, want %q", TrackerTokenFileEnv, got, daemonTrackerPath)
			}
			if got := envValuesNamed(ctr, TrackerAllowHTTPHostEnv); !slices.Equal(got, []string{TrackerName}) {
				t.Errorf("%s = %q, want %q", TrackerAllowHTTPHostEnv, got, TrackerName)
			}
			i := slices.IndexFunc(ctr.VolumeMounts, func(m VolumeMount) bool { return m.Name == daemonTrackerTokenVolume })
			if i < 0 || ctr.VolumeMounts[i].MountPath != daemonTrackerDir || !ctr.VolumeMounts[i].ReadOnly {
				t.Errorf("the token copy is not mounted read-only at %s: %+v", daemonTrackerDir, ctr.VolumeMounts)
			}
			secret := renderVolume(pod, daemonTrackerTokenSecretVolume)
			if secret == nil || secret.Secret == nil || secret.Secret.SecretName != testDaemonTrackerTokenSecret ||
				secret.Secret.DefaultMode == nil || *secret.Secret.DefaultMode != bdGatewayTokenSecretMode ||
				len(secret.Secret.Items) != 1 || secret.Secret.Items[0].Key != BdGatewayTokenKey {
				t.Errorf("the token volume is %+v, want the Secret at the gateway's mode with only the %q key", secret, BdGatewayTokenKey)
			}
			j := slices.IndexFunc(pod.InitContainers, func(c Container) bool { return c.Name == daemonTrackerTokenInit })
			if j < 0 || !strings.Contains(strings.Join(pod.InitContainers[j].Command, " "), "cp /tracker-secrets/* /tracker/ && chmod 0600 /tracker/*") {
				t.Errorf("the pod has no init container that copies the token at 0600")
			}
		})
	}
}

// TestDaemonTrackerTokenCopyIsMemoryBacked holds the daemon's and the dashboard's token copy
// to a memory-backed emptyDir, so the copy never lands on the node's disk.
func TestDaemonTrackerTokenCopyIsMemoryBacked(t *testing.T) {
	t.Parallel()
	dash := dashboardValues(t)
	dash.Tracker, dash.TrackerDSNSecret = true, "town-tracker-dsn"
	dash.DaemonTrackerTokenSecret = testDaemonTrackerTokenSecret
	v := trackerValues(t)
	v.DaemonTrackerTokenSecret = testDaemonTrackerTokenSecret
	pods := map[string]PodSpec{
		"the daemon":    mustBuild(t, v).Deployment.Spec.Template.Spec,
		"the dashboard": mustBuild(t, dash).DashboardDeployment.Spec.Template.Spec,
	}
	for name, pod := range pods {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tokenCopy := renderVolume(pod, daemonTrackerTokenVolume)
			if tokenCopy == nil || tokenCopy.EmptyDir == nil || tokenCopy.EmptyDir.Medium != "Memory" {
				t.Errorf("the token copy is %+v, want an emptyDir with medium Memory", tokenCopy)
			}
		})
	}
}

// TestDaemonTrackerTokenEmptyRendersAsBefore holds a render with no token Secret to the golden.
func TestDaemonTrackerTokenEmptyRendersAsBefore(t *testing.T) {
	t.Parallel()
	built := mustBuild(t, trackerValues(t))
	compareGolden(t, filepath.Join(packageDir(t), "testdata"), "deployment-tracker.yaml", document(t, built.Deployment))
}

// TestDaemonTrackerTokenRefusals drives each bad combination; each refusal names its fields.
func TestDaemonTrackerTokenRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(*Values)
		fields []string
	}{
		{"a name that is not a DNS-1123 subdomain", func(v *Values) { v.DaemonTrackerTokenSecret = "Daemon_Token" }, []string{"Values.DaemonTrackerTokenSecret"}},
		{"no tracker", func(v *Values) { v.Tracker, v.TrackerDSNSecret = false, "" }, []string{"Values.DaemonTrackerTokenSecret", "Values.Tracker"}},
		{"the tracker URL held back", func(v *Values) { v.NoTrackerURL = true }, []string{"Values.DaemonTrackerTokenSecret", "Values.NoTrackerURL"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := trackerValues(t)
			v.DaemonTrackerTokenSecret = testDaemonTrackerTokenSecret
			tc.mutate(&v)
			m, err := Build(v)
			if err == nil {
				t.Fatal("Build accepted the daemon's token Secret")
			}
			for _, field := range tc.fields {
				if !strings.Contains(err.Error(), field) {
					t.Errorf("Build refused with %q, want the error to name %q", err, field)
				}
			}
			if m.Deployment.Kind != "" {
				t.Errorf("a refused Build returned a daemon Deployment")
			}
		})
	}
}
