package cmd

import (
	"reflect"
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// TestLiveTracker holds liveTracker to the trackerd and dump flags it reads and
// to each refusal it makes.
func TestLiveTracker(t *testing.T) {
	t.Parallel()
	const (
		trackerd = `{"spec":{"template":{"spec":{"containers":[{"name":"` + k8sdaemon.TrackerName + `","env":[{"name":"` + k8sdaemon.TrackerDSNEnv + `","valueFrom":{"secretKeyRef":{"name":"tracker-dsn","key":"dsn"}}}]}]}}}}`
		cronJob  = `{"spec":{"jobTemplate":{"spec":{"template":{"spec":{"containers":[{"name":"` + k8sdaemon.TrackerBackupDumpContainer + `","image":"postgres:17"}]}}}}}}`
	)
	cases := []struct {
		name, deploy, backup, wantErr string
		want                          liveTrackerFlags
	}{
		{name: "a trackerd with no dump answers the secret and no backup", deploy: trackerd, backup: `null`, want: liveTrackerFlags{tracker: true, trackerDSNSecret: "tracker-dsn"}},
		{name: "a dump CronJob answers its image", deploy: trackerd, backup: cronJob, want: liveTrackerFlags{tracker: true, trackerDSNSecret: "tracker-dsn", trackerBackup: true, trackerBackupImage: "postgres:17"}},
		{name: "no tracker answers the zero flags", deploy: `null`, backup: `null`, want: liveTrackerFlags{}},
		{name: "a dump with no trackerd is refused", deploy: `null`, backup: cronJob, wantErr: "no " + k8sdaemon.TrackerName + " Deployment"},
		{name: "a deploy that is not a Deployment is refused", deploy: `{"spec":{}}`, backup: `null`, wantErr: "spec.template.spec is missing or not an object"},
		{name: "a Deployment without a trackerd container is refused", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`, backup: `null`, wantErr: `no "trackerd" container`},
		{name: "an env that is not a list is refused", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"trackerd","env":"TRACKER_DSN"}]}}}}`, backup: `null`, wantErr: "env is not a list"},
		{name: "an env entry that is not an object is refused", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"trackerd","env":["` + k8sdaemon.TrackerDSNEnv + `"]}]}}}}`, backup: `null`, wantErr: "env holds an entry that is not an object"},
		{name: "two TRACKER_DSN entries are refused", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"trackerd","env":[{"name":"TRACKER_DSN","valueFrom":{"secretKeyRef":{"name":"first"}}},{"name":"TRACKER_DSN","valueFrom":{"secretKeyRef":{"name":"second"}}}]}]}}}}`, backup: `null`, wantErr: "names TRACKER_DSN twice"},
		{name: "a TRACKER_DSN entry with no secretKeyRef is refused", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"trackerd","env":[{"name":"TRACKER_DSN","value":"dsn"}]}]}}}}`, backup: `null`, wantErr: "entry has no secretKeyRef name"},
		{name: "a trackerd with no env is refused", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"trackerd"}]}}}}`, backup: `null`, wantErr: "has no TRACKER_DSN entry"},
		{name: "no TRACKER_DSN entry is refused", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"trackerd","env":[{"name":"OTHER","value":"x"}]}]}}}}`, backup: `null`, wantErr: "has no TRACKER_DSN entry"},
		{name: "a CronJob that is not a CronJob is refused", deploy: trackerd, backup: `{"spec":{}}`, wantErr: "spec.template.spec is missing or not an object"},
		{name: "a dump CronJob without the dump container is refused", deploy: trackerd, backup: `{"spec":{"jobTemplate":{"spec":{"template":{"spec":{"containers":[{"name":"tracker-copy"}]}}}}}}`, wantErr: `no "trackerbackup" container, so the dump image is not read`},
		{name: "a dump with no image is refused", deploy: trackerd, backup: `{"spec":{"jobTemplate":{"spec":{"template":{"spec":{"containers":[{"name":"trackerbackup"}]}}}}}}`, wantErr: `no "trackerbackup" container image`},
		{name: "a hostPath dump volume answers its path", deploy: trackerd, backup: backupCronJob(`[{"name":"tracker-backup","hostPath":{"path":"/var/lib/gt/tracker-backups"}}]`), want: liveTrackerFlags{tracker: true, trackerDSNSecret: "tracker-dsn", trackerBackup: true, trackerBackupImage: "postgres:17", trackerBackupHostPath: "/var/lib/gt/tracker-backups"}},
		{name: "a claim dump volume answers no path", deploy: trackerd, backup: backupCronJob(`[{"name":"tracker-backup","persistentVolumeClaim":{"claimName":"tracker-backup"}}]`), want: liveTrackerFlags{tracker: true, trackerDSNSecret: "tracker-dsn", trackerBackup: true, trackerBackupImage: "postgres:17"}},
		{name: "a hostPath dump volume with no path is refused", deploy: trackerd, backup: backupCronJob(`[{"name":"tracker-backup","hostPath":{"path":""}}]`), wantErr: `volume is a hostPath volume with no path`},
		{name: "dump volumes that are not a list are refused", deploy: trackerd, backup: backupCronJob(`"tracker-backup"`), wantErr: "spec.template.spec.volumes is not a list"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := liveTracker(liveDecoded(t, tc.deploy), liveDecoded(t, tc.backup))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != (liveTrackerFlags{}) {
					t.Fatalf("liveTracker() = %+v, %v; want an error containing %q and no flags", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("liveTracker() = %+v, %v; want %+v, no error", got, err, tc.want)
			}
		})
	}
}

// backupCronJob is a dump CronJob answer with the given volumes list.
func backupCronJob(volumes string) string {
	return `{"spec":{"jobTemplate":{"spec":{"template":{"spec":{"containers":[{"name":"` + k8sdaemon.TrackerBackupDumpContainer + `","image":"postgres:17"}],"volumes":` + volumes + `}}}}}}`
}

// TestLiveTrackerReadsTheDumpHostPath holds liveFlagsFromObjects to the dump
// CronJob's hostPath path, and a claim yields none.
func TestLiveTrackerReadsTheDumpHostPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, volumes, want string }{
		{"a hostPath dump volume yields its path", `[{"name":"tracker-backup","hostPath":{"path":"/var/lib/gt/tracker-backups"}}]`, "/var/lib/gt/tracker-backups"},
		{"a claim dump volume yields no path", `[{"name":"tracker-backup","persistentVolumeClaim":{"claimName":"tracker-backup"}}]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			objs := liveClusterObjects(t)
			objs.backup = liveDecoded(t, backupCronJob(tc.volumes))
			got, err := liveFlagsFromObjects(objs, "gt", liveObjectsXDG, liveObjectsNoHome)
			if err != nil {
				t.Fatalf("liveFlagsFromObjects: %v", err)
			}
			if got.trackerBackupHostPath != tc.want {
				t.Fatalf("trackerBackupHostPath = %q; want %q", got.trackerBackupHostPath, tc.want)
			}
		})
	}
}

// TestLiveDaemonTrackerURL holds liveDaemonTrackerURL to the TRACKER_URL entry it
// reads, each refusal it makes, and never returning the entry's value.
func TestLiveDaemonTrackerURL(t *testing.T) {
	t.Parallel()
	const trackerValue = "http://trackerd:7434"
	cases := []struct {
		name, daemon, wantErr string
		want                  bool
	}{
		{name: "a daemon env holding TRACKER_URL reads true", daemon: `{"spec":{"template":{"spec":{"containers":[{"name":"daemon","env":[{"name":"` + k8sdaemon.TrackerURLEnv + `","value":"` + trackerValue + `"}]}]}}}}`, want: true},
		{name: "a daemon env lacking TRACKER_URL reads false", daemon: `{"spec":{"template":{"spec":{"containers":[{"name":"daemon","env":[{"name":"OTHER","value":"x"}]}]}}}}`},
		{name: "a nil daemon object is refused", daemon: `null`, wantErr: "the live daemon object is missing"},
		{name: "a daemon with no daemon container is refused", daemon: `{"spec":{"template":{"spec":{"containers":[{"name":"trackerd"}]}}}}`, wantErr: `has no "daemon" container`},
		{name: "a daemon container with no env list is refused", daemon: `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`, wantErr: "env is absent or not a list"},
		{name: "an env that is not a list is refused", daemon: `{"spec":{"template":{"spec":{"containers":[{"name":"daemon","env":"TRACKER_URL"}]}}}}`, wantErr: "env is absent or not a list"},
		{name: "an env entry that is not an object is refused", daemon: `{"spec":{"template":{"spec":{"containers":[{"name":"daemon","env":[{"name":"` + k8sdaemon.TrackerURLEnv + `","value":"` + trackerValue + `"},"x"]}]}}}}`, wantErr: "holds an entry that is not an object"},
		{name: "containers that is not a list is refused", daemon: `{"spec":{"template":{"spec":{"containers":"daemon"}}}}`, wantErr: "containers is not a list"},
		{name: "a daemon with no pod spec is refused", daemon: `{"spec":{}}`, wantErr: "spec.template.spec is missing or not an object"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := liveDaemonTrackerURL(liveDecoded(t, tc.daemon))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || strings.Contains(err.Error(), trackerValue) || got {
					t.Fatalf("liveDaemonTrackerURL() = %v, %v; want an error containing %q, no value, and false", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("liveDaemonTrackerURL() = %v, %v; want %v, no error", got, err, tc.want)
			}
		})
	}
}

// daemonWithVolumes is a decoded-shape daemon Deployment whose pod spec holds
// the given volume entries, each a JSON object.
func daemonWithVolumes(volumes ...string) string {
	return `{"spec":{"template":{"spec":{"volumes":[` + strings.Join(volumes, ",") + `]}}}}`
}

// daemonTokenVolume is the daemon's tracker token volume naming secret.
func daemonTokenVolume(secret string) string {
	return `{"name":"` + liveDaemonTrackerTokenSecretVolume + `","secret":{"secretName":"` + secret + `"}}`
}

// TestLiveDaemonTrackerTokenSecret holds liveDaemonTrackerTokenSecret to the Secret
// name on the daemon's token volume, an absent volume, and each refusal it makes.
func TestLiveDaemonTrackerTokenSecret(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, daemon, wantErr, want string
	}{
		{name: "a daemon with the token volume records its Secret name", daemon: daemonWithVolumes(daemonTokenVolume("tracker-token")), want: "tracker-token"},
		{name: "a daemon with no token volume records nothing", daemon: daemonWithVolumes(`{"name":"other","secret":{"secretName":"x"}}`)},
		{name: "a daemon with no volumes records nothing", daemon: `{"spec":{"template":{"spec":{"containers":[]}}}}`},
		{name: "a token volume with no secretName is refused", daemon: daemonWithVolumes(`{"name":"` + liveDaemonTrackerTokenSecretVolume + `","emptyDir":{}}`), wantErr: "has no secretName"},
		{name: "a token volume with an empty secretName is refused", daemon: daemonWithVolumes(daemonTokenVolume("")), wantErr: "has no secretName"},
		{name: "a token volume that is not an object is refused", daemon: `{"spec":{"template":{"spec":{"volumes":["` + liveDaemonTrackerTokenSecretVolume + `"]}}}}`, wantErr: "is not an object"},
		{name: "two token volumes are refused", daemon: daemonWithVolumes(daemonTokenVolume("a"), daemonTokenVolume("b")), wantErr: "twice"},
		{name: "a daemon with no pod spec is refused", daemon: `{"spec":{}}`, wantErr: "spec.template.spec is missing or not an object"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := liveDaemonTrackerTokenSecret(liveDecoded(t, tc.daemon))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != "" {
					t.Fatalf("liveDaemonTrackerTokenSecret() = %q, %v; want an error containing %q and no name", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("liveDaemonTrackerTokenSecret() = %q, %v; want %q, no error", got, err, tc.want)
			}
		})
	}
}

// TestTownClusterLiveDaemonTrackerTokenRecorded holds liveFlagsFromObjects to the
// daemon's token Secret name: a live daemon with the token volume records it in
// the flags the render replays.
func TestTownClusterLiveDaemonTrackerTokenRecorded(t *testing.T) {
	t.Parallel()
	objs := liveClusterObjects(t)
	pod := objs.daemon["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	pod["volumes"] = append(pod["volumes"].([]any), map[string]any{
		"name":   liveDaemonTrackerTokenSecretVolume,
		"secret": map[string]any{"secretName": "daemon-tracker-token"},
	})
	got, err := liveFlagsFromObjects(objs, "gt", liveObjectsXDG, liveObjectsNoHome)
	if err != nil {
		t.Fatalf("liveFlagsFromObjects: %v", err)
	}
	if got.daemonTrackerTokenSecret != "daemon-tracker-token" {
		t.Fatalf("liveFlagsFromObjects() daemonTrackerTokenSecret = %q; want %q", got.daemonTrackerTokenSecret, "daemon-tracker-token")
	}
}

// TestTownClusterLiveDaemonTrackerTokenRefuses holds liveFlagsFromObjects to the
// token volume's refusal while trackerd renders, and to reading no token volume
// when no trackerd renders: the same nameless volume is then no error and records
// nothing.
func TestTownClusterLiveDaemonTrackerTokenRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		mutate  func(o *liveObjects)
		wantErr string
	}{
		{name: "a rendered trackerd with a token volume that has no secretName is refused", wantErr: "has no secretName"},
		{name: "no trackerd and no dump reads no token volume", mutate: func(o *liveObjects) {
			o.tracker, o.backup = nil, nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			objs := liveClusterObjects(t)
			pod := objs.daemon["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
			pod["volumes"] = append(pod["volumes"].([]any), map[string]any{
				"name":     liveDaemonTrackerTokenSecretVolume,
				"emptyDir": map[string]any{},
			})
			if tc.mutate != nil {
				tc.mutate(&objs)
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
			if got.daemonTrackerTokenSecret != "" {
				t.Errorf("daemonTrackerTokenSecret = %q, want nothing recorded", got.daemonTrackerTokenSecret)
			}
		})
	}
}
