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
// the flag reaches Values.TrackerBackupHostPath, the render carries no
// tracker-backup claim and no reader Pod, each refusal names the flag, and the
// restore guide names the control VM mount check and the host-directory layout.
func TestTownClusterRenderTrackerBackupHostPath(t *testing.T) {
	t.Parallel()

	const hostPath = "/Users/Shared/gt-backups/tracker"
	const backupImage = "registry.example.test/library/postgres@sha256:" +
		"0000000000000000000000000000000000000000000000000000000000000002"

	hostFixture := func(t *testing.T) clusterRenderFlags {
		t.Helper()
		f := clusterRenderFixture(t)
		f.tracker = true
		f.trackerDSNSecret = "gt-trackerd-dsn"
		f.proxyImage = clusterRenderDaemonDigest
		f.hostGateway = "192.168.64.1"
		f.trackerBackup = true
		f.trackerBackupImage = backupImage
		f.trackerBackupHostPath = hostPath
		return f
	}

	t.Run("the flag reaches Values and writes no claim or reader Pod", func(t *testing.T) {
		t.Parallel()
		f := hostFixture(t)
		var out bytes.Buffer
		d := clusterRenderTestDeps(t, &out)
		var built k8sdaemon.Values
		d.build = func(v k8sdaemon.Values) (k8sdaemon.Manifests, error) {
			built = v
			return k8sdaemon.Build(v)
		}
		if err := runClusterRender(d, f); err != nil {
			t.Fatalf("render: %v", err)
		}
		if built.TrackerBackupHostPath != hostPath {
			t.Errorf("Values.TrackerBackupHostPath = %q, want %q", built.TrackerBackupHostPath, hostPath)
		}
		if !built.TrackerBackup {
			t.Error("Values.TrackerBackup is off, want the flag with --tracker-backup set")
		}
		want := []string{
			"01-namespace-gt.yaml",
			"02-persistentvolumeclaim-town-state.yaml",
			"03-persistentvolumeclaim-landing-work.yaml",
			"04-persistentvolumeclaim-dolt-backup.yaml",
			"05-serviceaccount-daemon.yaml",
			"06-service-forgejo.yaml",
			"07-service-trackerd.yaml",
			"08-role-deployer-secret-names.yaml",
			"09-rolebinding-deployer-secret-names.yaml",
			"10-rolebinding-daemon-sweep-runner.yaml",
			"11-rolebinding-daemon-gt-ci-cache-trim.yaml",
			"12-clusterrolebinding-daemon-gt-sweep-reader.yaml",
			"13-deployment-daemon.yaml",
			"14-deployment-trackerd.yaml",
			"15-cronjob-tracker-backup.yaml",
		}
		if got := dirNames(t, f.out); !slices.Equal(got, want) {
			t.Fatalf("file names = %v, want %v", got, want)
		}
		cron, err := os.ReadFile(filepath.Join(f.out, "15-cronjob-tracker-backup.yaml"))
		if err != nil {
			t.Fatalf("reading the CronJob: %v", err)
		}
		var cj struct {
			Spec struct {
				JobTemplate struct {
					Spec struct {
						Template struct {
							Spec struct {
								Volumes []struct {
									HostPath *struct {
										Path string `yaml:"path"`
									} `yaml:"hostPath"`
								} `yaml:"volumes"`
							} `yaml:"spec"`
						} `yaml:"template"`
					} `yaml:"spec"`
				} `yaml:"jobTemplate"`
			} `yaml:"spec"`
		}
		if err := yaml.Unmarshal(cron, &cj); err != nil {
			t.Fatalf("the CronJob does not parse back: %v", err)
		}
		found := false
		for _, vol := range cj.Spec.JobTemplate.Spec.Template.Spec.Volumes {
			if vol.HostPath != nil && vol.HostPath.Path == hostPath {
				found = true
			}
		}
		if !found {
			t.Errorf("the CronJob does not mount the host directory %s:\n%s", hostPath, cron)
		}
		if strings.Contains(out.String(), "tracker-backup-reader") {
			t.Errorf("the output names a reader Pod with a host directory:\n%s", out.String())
		}
	})

	t.Run("each refusal names the flag and writes nothing", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name   string
			mutate func(*clusterRenderFlags)
			want   string
		}{
			{"without --tracker-backup", func(f *clusterRenderFlags) {
				f.trackerBackup = false
				f.trackerBackupImage = ""
			}, "--tracker-backup-host-path needs --tracker-backup"},
			{"on a rehearsal", func(f *clusterRenderFlags) {
				f.rehearsal = true
				f.forgeHost = ""
				f.namespace = "gt-rehearsal"
			}, "--tracker-backup-host-path is for a live render"},
			{"a relative path", func(f *clusterRenderFlags) {
				f.trackerBackupHostPath = "gt-backups/tracker"
			}, "--tracker-backup-host-path"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				f := hostFixture(t)
				tt.mutate(&f)
				before := outState(f.out)
				var out bytes.Buffer
				err := runClusterRender(clusterRenderTestDeps(t, &out), f)
				requireErrorNames(t, err, tt.want)
				if out.Len() != 0 {
					t.Errorf("a refused render printed %q", out.String())
				}
				if after := outState(f.out); after != before {
					t.Errorf("a refused render changed --out: before %q, after %q", before, after)
				}
			})
		}
	})

	t.Run("the restore guide names the VM mount check and the host-directory layout", func(t *testing.T) {
		t.Parallel()
		data, err := os.ReadFile(filepath.Join("..", "..", "docs", "tracker-restore.md"))
		if err != nil {
			t.Fatalf("reading docs/tracker-restore.md: %v", err)
		}
		doc := string(data)
		const check = "colima ssh --profile gt-control -- test -d ~/gt-backups/tracker"
		lines := strings.Split(doc, "\n")
		status := -1
		for i, line := range lines {
			if strings.TrimSpace(line) == "> Status: current" {
				status = i
				break
			}
		}
		if status < 0 {
			t.Fatal("docs/tracker-restore.md has no > Status: current block")
		}
		first := ""
		for _, line := range lines[status+1:] {
			if strings.TrimSpace(line) != "" {
				first = line
				break
			}
		}
		if !strings.Contains(first, check) {
			t.Errorf("the first line under the status block = %q, want the mount check %q", first, check)
		}
		if !strings.Contains(first, "exit 0") {
			t.Errorf("the mount check line = %q, want it to require exit 0", first)
		}
		if flag := strings.Index(doc, "--tracker-backup-host-path"); flag >= 0 && flag < strings.Index(doc, check) {
			t.Error("the guide uses --tracker-backup-host-path before the mount check")
		}
		start := strings.Index(doc, "## What is on disk\n")
		if start < 0 {
			t.Fatal("docs/tracker-restore.md has no ## What is on disk section")
		}
		section := doc[start+len("## What is on disk\n"):]
		if next := strings.Index(section, "\n## "); next >= 0 {
			section = section[:next]
		}
		flow := strings.Join(strings.Fields(section), " ")
		if !strings.Contains(flow, "--tracker-backup-host-path") ||
			!strings.Contains(flow, "written straight into that host directory and no reader Pod is needed") {
			t.Errorf("## What is on disk = %q, want the flag, the host directory and no reader Pod needed", flow)
		}
	})
}
