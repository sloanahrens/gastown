package cmd

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/imagevalues"
)

type snapshotEnvReader func(string) (map[string]string, error)

// snapshotContainerEnv is the production reader: containerEnvFor, which drops secrets.
func snapshotContainerEnv(root string) (map[string]string, error) {
	return containerEnvFor(root, config.LoadDaemonEnv, settingsFS{readDir: os.ReadDir, read: os.ReadFile, eval: filepath.EvalSymlinks})
}

// snapshotFixture writes a town whose four inputs are readable and whose
// daemon.env holds DS_TOKEN; its path values sit under /var/empty, never a home.
func snapshotFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	gastownDir := filepath.Join(root, "gastown")
	for _, dir := range []string{filepath.Join(gastownDir, "deploy", "values"), filepath.Join(gastownDir, "deploy", "daemon"), filepath.Join(root, "settings")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("make %s: %v", dir, err)
		}
	}
	if err := saveRenderFlags(renderFlagsPathIn(root), clusterRenderFlags{dir: "/var/empty/out", out: "/var/empty/out",
		namespace: "snapshot-ns", mountedSecrets: []string{"settings-creds"}, mountedSecretsGiven: true}); err != nil {
		t.Fatalf("write the recorded flags: %v", err)
	}
	writeTestFile(t, imagevalues.PathIn(gastownDir), "images\n")
	writeTestFile(t, filepath.Join(gastownDir, secretsManifestRelPath), "secrets\n")
	writeTestFile(t, config.DaemonEnvPath(root), "GT_SNAPSHOT_TWO=2\nDS_TOKEN=secret-value\nGT_SNAPSHOT_ONE=1\n")
	return root
}

func TestDeployerSnapshotFiles(t *testing.T) {
	t.Parallel()
	root := snapshotFixture(t)
	files, err := deployerSnapshotFiles(root, snapshotContainerEnv)
	if err != nil {
		t.Fatalf("deployerSnapshotFiles: %v", err)
	}
	// The four paths are a set: sort both sides before comparing, and keep
	// indexing the unsorted want below to read each file's contents.
	want := []string{filepath.Join("gastown", renderFlagsRelPath), filepath.Join("gastown", imagevalues.DefaultRelPath), filepath.Join("gastown", secretsManifestRelPath), filepath.Join("settings", "daemon.env")}
	if got, wantSorted := slices.Sorted(maps.Keys(files)), slices.Sorted(slices.Values(want)); !slices.Equal(got, wantSorted) {
		t.Fatalf("paths = %v, want %v", got, wantSorted)
	}
	var rec renderFlagsRecord
	if err := json.Unmarshal(files[want[0]], &rec); err != nil {
		t.Fatalf("decode the recorded flags: %v", err)
	}
	if rec.Dir != "" || rec.Out != "" || rec.Namespace != "snapshot-ns" {
		t.Errorf("recorded flags = %+v, want dir and out empty and the rest unchanged", rec)
	}
	for path, content := range map[string]string{want[1]: "images\n", want[2]: "secrets\n", want[3]: "GT_SNAPSHOT_ONE=1\nGT_SNAPSHOT_TWO=2\n"} {
		if got := string(files[path]); got != content {
			t.Errorf("%s = %q, want %q", path, got, content)
		}
	}
}

func TestDeployerSnapshotFilesRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		wantFile  func(root string) string // the file the refusal must name
		wantKey   string                   // the key the refusal must name, when set
		wantLine  string                   // the location the refusal must name, when set
		markers   []string                 // values that must never appear in the refusal
		missing   bool
		path      string // the input replaced with a directory, when set
		flags     *clusterRenderFlags
		daemonEnv string // replaces settings/daemon.env, read through the real reader
		env       snapshotEnvReader
	}{
		{name: "record missing", missing: true, env: snapshotContainerEnv,
			wantFile: func(root string) string { return renderFlagsPathIn(root) }},
		{name: "record without mounted secrets", flags: &clusterRenderFlags{namespace: "snapshot-ns"}, env: snapshotContainerEnv,
			wantFile: func(root string) string { return renderFlagsPathIn(root) }},
		{name: "record unreadable", path: "record", env: snapshotContainerEnv,
			wantFile: func(root string) string { return renderFlagsPathIn(root) }},
		{name: "image values unreadable", path: "images", env: snapshotContainerEnv,
			wantFile: func(root string) string { return imagevalues.PathIn(filepath.Join(root, "gastown")) }},
		{name: "secrets manifest unreadable", path: "manifest", env: snapshotContainerEnv,
			wantFile: func(root string) string { return filepath.Join(root, "gastown", secretsManifestRelPath) }},
		{name: "environment unreadable", env: func(string) (map[string]string, error) { return nil, errors.New("unreadable") },
			wantFile: func(root string) string { return config.DaemonEnvPath(root) }},
		{name: "secret-named key", wantKey: "DS_TOKEN", markers: []string{"secret-value"},
			wantFile: func(root string) string { return config.DaemonEnvPath(root) },
			env: func(string) (map[string]string, error) {
				return map[string]string{"GT_SNAPSHOT_ONE": "1", "DS_TOKEN": "secret-value"}, nil
			}},
		{name: "value holding a newline", wantKey: "GT_SNAPSHOT_ONE",
			markers:  []string{"snapshot-first-7c31", "snapshot-second-9a2d"},
			wantFile: func(root string) string { return config.DaemonEnvPath(root) },
			env: func(string) (map[string]string, error) {
				return map[string]string{"GT_SNAPSHOT_ONE": "snapshot-first-7c31\nsnapshot-second-9a2d"}, nil
			}},
		{name: "daemon.env line without '='", daemonEnv: "GT_SNAPSHOT_ONE=1\nsnapshot-marker-6b2e\n",
			markers: []string{"snapshot-marker-6b2e"}, wantLine: "line 2", env: snapshotContainerEnv,
			wantFile: func(root string) string { return config.DaemonEnvPath(root) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root := snapshotFixture(t)
			paths := map[string]string{"record": renderFlagsPathIn(root), "images": imagevalues.PathIn(filepath.Join(root, "gastown")),
				"manifest": filepath.Join(root, "gastown", secretsManifestRelPath)}
			if tt.missing {
				if err := os.Remove(paths["record"]); err != nil {
					t.Fatal(err)
				}
			} else if tt.flags != nil {
				if err := saveRenderFlags(paths["record"], *tt.flags); err != nil {
					t.Fatal(err)
				}
			} else if tt.path != "" {
				if err := os.Remove(paths[tt.path]); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(paths[tt.path], 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tt.daemonEnv != "" {
				writeTestFile(t, config.DaemonEnvPath(root), tt.daemonEnv)
			}
			files, err := deployerSnapshotFiles(root, tt.env)
			if err == nil || files != nil {
				t.Fatalf("deployerSnapshotFiles = %d files, want a refusal with no files", len(files))
			}
			// The refusal text can hold a daemon.env value, so no message
			// prints it: name the file, key or location that must be there.
			got := err.Error()
			if want := tt.wantFile(root); !strings.Contains(got, want) {
				t.Errorf("the refusal does not name %s", want)
			}
			if tt.wantKey != "" && !strings.Contains(got, tt.wantKey) {
				t.Errorf("the refusal does not name the key %q", tt.wantKey)
			}
			if tt.wantLine != "" && !strings.Contains(got, tt.wantLine) {
				t.Errorf("the refusal does not name %q", tt.wantLine)
			}
			for _, marker := range tt.markers {
				if strings.Contains(got, marker) {
					t.Errorf("the refusal echoes a daemon.env value")
				}
			}
		})
	}
}
