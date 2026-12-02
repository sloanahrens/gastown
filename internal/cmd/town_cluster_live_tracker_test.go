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
		{name: "an env entry that is not an object is refused", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"trackerd","env":["` + k8sdaemon.TrackerDSNEnv + `"]}]}}}}`, backup: `null`, wantErr: "env holds an entry that is not an object"},
		{name: "a TRACKER_DSN entry with no secretKeyRef is refused", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"trackerd","env":[{"name":"TRACKER_DSN","value":"dsn"}]}]}}}}`, backup: `null`, wantErr: "entry has no secretKeyRef name"},
		{name: "no TRACKER_DSN entry is refused", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"trackerd","env":[{"name":"OTHER","value":"x"}]}]}}}}`, backup: `null`, wantErr: "has no TRACKER_DSN entry"},
		{name: "a CronJob that is not a CronJob is refused", deploy: trackerd, backup: `{"spec":{}}`, wantErr: "spec.template.spec is missing or not an object"},
		{name: "a dump with no image is refused", deploy: trackerd, backup: `{"spec":{"jobTemplate":{"spec":{"template":{"spec":{"containers":[{"name":"trackerbackup"}]}}}}}}`, wantErr: "no " + k8sdaemon.TrackerBackupDumpContainer + " container image"},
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
