package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"gopkg.in/yaml.v3"
)

// TestTownClusterRenderTrackerBackupHostPath holds --tracker-backup-host-path:
// the rendered tracker-backup volume's hostPath equals the flag's value,
// surrounding spaces trimmed, with no claim or reader Pod; each refusal names
// the flag and writes nothing.
func TestTownClusterRenderTrackerBackupHostPath(t *testing.T) {
	t.Parallel()

	const hostPath = "/Users/Shared/gt-backups/tracker"
	const backupImage = "registry.example.test/library/postgres@sha256:" +
		"0000000000000000000000000000000000000000000000000000000000000002"

	live := func(t *testing.T) clusterRenderFlags {
		t.Helper()
		f := clusterRenderFixture(t)
		f.tracker, f.trackerDSNSecret, f.proxyImage = true, "gt-trackerd-dsn", clusterRenderDaemonDigest
		f.hostGateway, f.trackerBackup, f.trackerBackupImage = "192.168.64.1", true, backupImage
		f.trackerBackupHostPath = hostPath
		return f
	}

	t.Run("the rendered volume mounts the trimmed host path", func(t *testing.T) {
		t.Parallel()
		f := live(t)
		f.trackerBackupHostPath = "  " + hostPath + "  "
		var out bytes.Buffer
		if err := runClusterRender(clusterRenderTestDeps(t, &out), f); err != nil {
			t.Fatalf("render: %v", err)
		}
		names := dirNames(t, f.out)
		if i := slices.IndexFunc(names, func(n string) bool {
			return strings.Contains(n, "tracker-backup-reader") || strings.Contains(n, "persistentvolumeclaim-tracker-backup")
		}); i >= 0 {
			t.Errorf("a host-directory render wrote %s, want no tracker-backup claim or reader Pod", names[i])
		}
		data, err := os.ReadFile(filepath.Join(f.out, "15-cronjob-tracker-backup.yaml"))
		if err != nil {
			t.Fatalf("reading the CronJob: %v", err)
		}
		var cj k8sdaemon.CronJob
		if err := yaml.Unmarshal(data, &cj); err != nil {
			t.Fatalf("parsing the CronJob: %v", err)
		}
		vols := cj.Spec.JobTemplate.Spec.Template.Spec.Volumes
		i := slices.IndexFunc(vols, func(v k8sdaemon.Volume) bool { return v.Name == k8sdaemon.TrackerBackupClaim })
		if i < 0 || vols[i].HostPath == nil || vols[i].HostPath.Path != hostPath {
			t.Errorf("the %s volume = %+v, want hostPath %q", k8sdaemon.TrackerBackupClaim, vols, hostPath)
		}
	})

	t.Run("each refusal names the flag and writes nothing", func(t *testing.T) {
		t.Parallel()
		for _, tt := range []struct {
			name   string
			mutate func(*clusterRenderFlags)
			want   string
		}{
			{"without --tracker-backup", func(f *clusterRenderFlags) { f.trackerBackup = false }, "--tracker-backup-host-path needs --tracker-backup"},
			{"on a rehearsal", func(f *clusterRenderFlags) { f.rehearsal, f.forgeHost, f.namespace = true, "", "gt-rehearsal" }, "--tracker-backup-host-path is for a live render"},
			{"a relative path", func(f *clusterRenderFlags) { f.trackerBackupHostPath = "gt-backups/tracker" }, "--tracker-backup-host-path"},
			{"a whitespace-only path", func(f *clusterRenderFlags) { f.trackerBackupHostPath = "   " }, "--tracker-backup-host-path is empty"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				f := live(t)
				tt.mutate(&f)
				before := outState(f.out)
				var out bytes.Buffer
				requireErrorNames(t, runClusterRender(clusterRenderTestDeps(t, &out), f), tt.want)
				if out.Len() != 0 || outState(f.out) != before {
					t.Errorf("a refused render printed %q or changed --out", out.String())
				}
			})
		}
	})
}
