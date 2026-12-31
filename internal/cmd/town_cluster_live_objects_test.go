package cmd

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	k8speopleeater "github.com/steveyegge/gastown/deploy/k8s/peopleeater"
)

// liveObjectsXDG and liveObjectsNoHome answer one fixed XDG config home, so the
// expected flags use the /xdg paths beside liveFlagsWant.
var (
	liveObjectsXDG    = func(key string) string { return map[string]string{"XDG_CONFIG_HOME": "/xdg"}[key] }
	liveObjectsNoHome = func() (string, error) { return "", errors.New("no home") }
)

// liveClusterObjects is a decoded full live cluster: the six objects
// liveFlagsFromObjects reads, holding the values liveFlagsWant expects.
func liveClusterObjects(t *testing.T) liveObjects {
	t.Helper()
	return liveObjects{
		daemon:      liveDecoded(t, `{"spec":{"template":{"metadata":{"annotations":{"`+k8sdaemon.PolecatImageAnnotation+`":"polecat@sha256:2"}},"spec":{"hostAliases":[{"ip":"192.168.64.1","hostnames":["host.docker.internal"]}],"containers":[{"name":"`+liveDaemonContainer+`","args":["--forge-host","forge.example"],"env":[{"name":"`+k8sdaemon.BdGatewayURLEnv+`","value":"http://gw.example"},{"name":"`+k8sdaemon.TrackerURLEnv+`","value":"http://trackerd:7434"}],"resources":{"requests":{"cpu":"2"},"limits":{"cpu":"4","memory":"8Gi"}}}],"initContainers":[{"name":"`+k8sdaemon.RegistryProxyContainer+`","image":"proxy@sha256:1","resources":{"requests":{"cpu":"1"}}},{"name":"`+k8sdaemon.GatewayProxyContainer+`","image":"proxy@sha256:1","resources":{"requests":{"cpu":"1"}}}],"volumes":[{"name":"`+k8sdaemon.DoltBackupClaim+`","hostPath":{"path":"`+k8sdaemon.DoltBackupPath+`"}},{"name":"`+k8sdaemon.TownStateBackupVolume+`","hostPath":{"path":"/t"}},{"name":"`+k8sdaemon.CloudReportsVolume+`","hostPath":{"path":"/r"}},{"name":"`+k8sdaemon.CloudReleasesVolume+`","hostPath":{"path":"/l"}},{"name":"`+k8sdaemon.HMConfigSecretName+`","secret":{"secretName":"`+k8sdaemon.HMConfigSecretName+`"}}]}}}}`),
		dashboard:   liveDecoded(t, `{"spec":{"template":{"spec":{"containers":[{"name":"`+k8sdaemon.DashboardName+`","env":[{"name":"`+k8sdaemon.BdGatewayURLEnv+`","value":"http://bd.example"}],"resources":{"requests":{"cpu":"100m","memory":"512Mi"}}}]}}}}`),
		tracker:     liveDecoded(t, `{"spec":{"template":{"spec":{"containers":[{"name":"`+k8sdaemon.TrackerName+`","env":[{"name":"`+k8sdaemon.TrackerDSNEnv+`","valueFrom":{"secretKeyRef":{"name":"tracker-dsn","key":"dsn"}}}]}]}}}}`),
		gateway:     liveDecoded(t, `{"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"`+k8sdaemon.BdGatewayName+`","command":["bdgw","serve","--max-concurrent","8","--heap-profile-bytes","4096","--child-memory-limit","512MiB","--require-dolt-sql-credential"],"env":[{"name":"GOMEMLIMIT","value":"7GiB"}],"resources":{"requests":{"cpu":"1","memory":"2Gi"},"limits":{"memory":"8Gi"}}}],"volumes":[{"name":"`+liveBdGatewayTokenSecretVolume+`","secret":{"secretName":"bd-tokens"}},{"name":"`+k8sdaemon.BdGatewayDoltCredentialSecretVolume+`","secret":{"secretName":"dolt-creds"}},{"name":"`+k8sdaemon.BdGatewayReservedActorsSecretVolume+`","secret":{"secretName":"reserved-actors"}},{"name":"`+k8sdaemon.BdGatewayDoltSQLCredentialSecretVolume+`","secret":{"secretName":"dolt-sql-cred"}}]}}}}`),
		backup:      liveDecoded(t, `{"spec":{"jobTemplate":{"spec":{"template":{"spec":{"containers":[{"name":"`+k8sdaemon.TrackerBackupDumpContainer+`","image":"dump:1"}]}}}}}}`),
		peopleEater: liveDecoded(t, `{"spec":{"template":{"spec":{"containers":[{"name":"`+k8speopleeater.Name+`","image":"pe@sha256:3"}]}}}}`),
	}
}

// TestTownClusterLiveFlagsFromObjectsJoin holds the flags a full cluster joins
// into to the literal liveFlagsWant, so a reader whose answer is dropped from
// the parts differs from it.
func TestTownClusterLiveFlagsFromObjectsJoin(t *testing.T) {
	t.Parallel()
	got, err := liveFlagsFromObjects(liveClusterObjects(t), "gt", liveObjectsXDG, liveObjectsNoHome)
	if err != nil {
		t.Fatalf("liveFlagsFromObjects: %v", err)
	}
	if want := liveFlagsWant("/xdg/gt", "/xdg/openshell"); !reflect.DeepEqual(got, want) {
		liveFlagsDiff(t, got, want)
	}
}

// TestTownClusterLiveFlagsFromObjectsAbsent holds the flags a cluster with no
// dashboard, trackerd, dump CronJob or people-eater Deployment joins into: each
// records false or "" and no value of its own.
func TestTownClusterLiveFlagsFromObjectsAbsent(t *testing.T) {
	t.Parallel()
	objs := liveClusterObjects(t)
	objs.dashboard, objs.tracker, objs.backup, objs.peopleEater = nil, nil, nil, nil
	got, err := liveFlagsFromObjects(objs, "gt", liveObjectsXDG, liveObjectsNoHome)
	if err != nil {
		t.Fatalf("liveFlagsFromObjects: %v", err)
	}
	want := liveFlagsWant("/xdg/gt", "/xdg/openshell")
	want.dashboard, want.dashboardCPURequest, want.dashboardMemoryRequest, want.bdGatewayURL = false, "", "", ""
	want.tracker, want.trackerDSNSecret, want.trackerBackup, want.trackerBackupImage = false, "", false, ""
	want.peopleEaterImage = ""
	if !reflect.DeepEqual(got, want) {
		liveFlagsDiff(t, got, want)
	}
}

// TestTownClusterLiveFlagsFromObjectsRefuses drives each reader's refusal: the
// error passes through and no flags are answered.
func TestTownClusterLiveFlagsFromObjectsRefuses(t *testing.T) {
	t.Parallel()
	daemonPod := func(o *liveObjects) map[string]any {
		return o.daemon["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	}
	cases := []struct {
		name   string
		mutate func(t *testing.T, o *liveObjects)
		want   string
	}{
		{"a daemon with no cpu limit", func(t *testing.T, o *liveObjects) {
			container := daemonPod(o)["containers"].([]any)[0].(map[string]any)
			delete(container["resources"].(map[string]any)["limits"].(map[string]any), "cpu")
		}, "--cpu has no live value"},
		{"a dashboard with no dashboard container", func(t *testing.T, o *liveObjects) {
			o.dashboard = liveDecoded(t, `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`)
		}, `no "dashboard" container`},
		{"a dolt-backup volume that is not a hostPath", func(t *testing.T, o *liveObjects) {
			delete(daemonPod(o)["volumes"].([]any)[0].(map[string]any), "hostPath")
		}, `volume "` + k8sdaemon.DoltBackupClaim + `" is not a hostPath volume`},
		{"a relay without the other", func(t *testing.T, o *liveObjects) {
			pod := daemonPod(o)
			pod["initContainers"] = pod["initContainers"].([]any)[:1]
		}, "only one of"},
		{"a dump CronJob with no tracker Deployment", func(t *testing.T, o *liveObjects) {
			o.tracker = nil
		}, "no " + k8sdaemon.TrackerName + " Deployment"},
		{"a people-eater Deployment with no people-eater container", func(t *testing.T, o *liveObjects) {
			o.peopleEater = liveDecoded(t, `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`)
		}, `"people-eater" container is absent`},
		{"an optional Secret volume named twice", func(t *testing.T, o *liveObjects) {
			pod := daemonPod(o)
			pod["volumes"] = append(pod["volumes"].([]any), map[string]any{"name": k8sdaemon.HMConfigSecretName})
		}, `names "` + k8sdaemon.HMConfigSecretName + `" twice`},
		{"a gateway above the replica cap", func(t *testing.T, o *liveObjects) {
			o.gateway["spec"].(map[string]any)["replicas"] = float64(3)
		}, "above the 2 a render runs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			objs := liveClusterObjects(t)
			tc.mutate(t, &objs)
			got, err := liveFlagsFromObjects(objs, "gt", liveObjectsXDG, liveObjectsNoHome)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("liveFlagsFromObjects() = %#v, %v; want an error containing %q", got, err, tc.want)
			}
			if !reflect.DeepEqual(got, clusterRenderFlags{}) {
				t.Errorf("flags = %#v, want the zero value", got)
			}
		})
	}
}

// TestLiveFlagsDaemonTrackerURL holds the recorded --no-daemon-tracker-url to
// the live trackerd and daemon env, and to the reader's refusal.
func TestLiveFlagsDaemonTrackerURL(t *testing.T) {
	t.Parallel()
	daemonContainer := func(t *testing.T, o *liveObjects) map[string]any {
		t.Helper()
		pod := o.daemon["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
		return pod["containers"].([]any)[0].(map[string]any)
	}
	// withoutTrackerURL is a cluster that runs trackerd but never gave the daemon TRACKER_URL.
	withoutTrackerURL := func(t *testing.T, o *liveObjects) {
		daemonContainer(t, o)["env"] = []any{map[string]any{"name": k8sdaemon.BdGatewayURLEnv, "value": "http://gw.example"}}
	}
	cases := []struct {
		name    string
		mutate  func(t *testing.T, o *liveObjects)
		want    bool
		wantErr string
	}{
		{name: "a live trackerd with a daemon env lacking TRACKER_URL records true", mutate: withoutTrackerURL, want: true},
		{name: "a live trackerd with TRACKER_URL in the daemon env records false"},
		{name: "no trackerd records false", mutate: func(t *testing.T, o *liveObjects) {
			o.tracker, o.backup = nil, nil
			withoutTrackerURL(t, o)
		}},
		{name: "an unreadable daemon env fails the recording", mutate: func(t *testing.T, o *liveObjects) {
			daemonContainer(t, o)["env"] = "TRACKER_URL"
		}, wantErr: "so TRACKER_URL is not read"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			objs := liveClusterObjects(t)
			if tc.mutate != nil {
				tc.mutate(t, &objs)
			}
			got, err := liveFlagsFromObjects(objs, "gt", liveObjectsXDG, liveObjectsNoHome)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("liveFlagsFromObjects() = %#v, %v; want an error containing %q", got, err, tc.wantErr)
				}
				if !reflect.DeepEqual(got, clusterRenderFlags{}) {
					t.Errorf("flags = %#v, want the zero value", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("liveFlagsFromObjects: %v", err)
			}
			if got.noDaemonTrackerURL != tc.want {
				t.Errorf("noDaemonTrackerURL = %t, want %t", got.noDaemonTrackerURL, tc.want)
			}
		})
	}
}
