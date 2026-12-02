package cmd

import (
	"strings"
	"testing"
)

// TestLiveDaemonHostPaths holds liveDaemonHostPaths to the daemon pod's live host directories and refuses a volume that is not a hostPath or has no path.
func TestLiveDaemonHostPaths(t *testing.T) {
	t.Parallel()
	deployment := func(volumes string) string {
		return `{"spec":{"template":{"spec":{"volumes":[` + volumes + `]}}}}`
	}
	const dolt = `{"name":"dolt-backup","hostPath":{"path":"/home/op/gt-backups/dolt"}}`
	const town = `{"name":"town-state-backup","hostPath":{"path":"/home/op/gt-backups/town-state"}}`
	cases := []struct {
		name, live, wantErr string
		want                liveHostPaths
	}{
		{name: "the live host paths are read and absent cloud volumes answer empty", live: deployment(dolt + "," + town), want: liveHostPaths{doltBackup: "/home/op/gt-backups/dolt", townStateBackup: "/home/op/gt-backups/town-state"}},
		{name: "a present cloud volume is read", live: deployment(dolt + "," + town + `,{"name":"cloud-reports","hostPath":{"path":"/home/op/cloud/reports"}}`), want: liveHostPaths{doltBackup: "/home/op/gt-backups/dolt", townStateBackup: "/home/op/gt-backups/town-state", cloudReports: "/home/op/cloud/reports"}},
		{name: "a dolt-backup volume that is a claim is refused, naming it", live: deployment(`{"name":"dolt-backup","persistentVolumeClaim":{"claimName":"dolt-backup"}}`), wantErr: `volume "dolt-backup" is not a hostPath volume`},
		{name: "a dolt-backup hostPath with an empty path is refused, naming it", live: deployment(`{"name":"dolt-backup","hostPath":{"path":""}}`), wantErr: `volume "dolt-backup" is not a hostPath volume`},
		{name: "a volumes field that is not a list is refused", live: `{"spec":{"template":{"spec":{"volumes":"dolt-backup"}}}}`, wantErr: "spec.template.spec.volumes is not a list"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := liveDaemonHostPaths(liveDecoded(t, tc.live))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("liveDaemonHostPaths() error = %v, want %q", err, tc.wantErr)
				}
			} else if err != nil || got != tc.want {
				t.Fatalf("liveDaemonHostPaths() = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}
