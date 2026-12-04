package cmd

import (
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
