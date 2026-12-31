package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	k8speopleeater "github.com/steveyegge/gastown/deploy/k8s/peopleeater"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/imagevalues"
)

type snapshotEnvReader func(string) (map[string]string, error)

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
	writeTestFile(t, filepath.Join(gastownDir, secretsManifestRelPath), "secrets\n")
	// The command parses the image values before writing, so the fixture holds a
	// pair that parses.
	images := imagevalues.Values{
		Daemon:  "registry.test:5000/town/" + imagevalues.DaemonImage + "@sha256:" + strings.Repeat("1", 64),
		Polecat: "registry.test:5000/town/" + imagevalues.PolecatImage + "@sha256:" + strings.Repeat("1", 64),
		Commit:  "0123456789abcdef0123456789abcdef01234567",
	}
	if err := imagevalues.Write(imagevalues.PathIn(gastownDir), images); err != nil {
		t.Fatalf("write the image values file: %v", err)
	}
	writeTestFile(t, config.DaemonEnvPath(root), "GT_SNAPSHOT_TWO=2\nDS_TOKEN=secret-value\nGT_SNAPSHOT_ONE=1\n")
	writeTestFile(t, config.TownSettingsPath(root), "{\"cli_theme\": \"dark\"}\n")
	return root
}

func TestDeployerSnapshotFiles(t *testing.T) {
	t.Parallel()
	root := snapshotFixture(t)
	files, err := deployerSnapshotFiles(root, snapshotContainerEnvFrom(os.ReadFile))
	if err != nil {
		t.Fatalf("deployerSnapshotFiles: %v", err)
	}
	images, err := os.ReadFile(imagevalues.PathIn(filepath.Join(root, "gastown")))
	if err != nil {
		t.Fatalf("reading the fixture image values: %v", err)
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
	for path, content := range map[string]string{want[1]: string(images), want[2]: "secrets\n", want[3]: "GT_SNAPSHOT_ONE=1\nGT_SNAPSHOT_TWO=2\n"} {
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
		{name: "record missing", missing: true, env: snapshotContainerEnvFrom(os.ReadFile),
			wantFile: func(root string) string { return renderFlagsPathIn(root) }},
		{name: "record without mounted secrets", flags: &clusterRenderFlags{namespace: "snapshot-ns"}, env: snapshotContainerEnvFrom(os.ReadFile),
			wantFile: func(root string) string { return renderFlagsPathIn(root) }},
		{name: "record unreadable", path: "record", env: snapshotContainerEnvFrom(os.ReadFile),
			wantFile: func(root string) string { return renderFlagsPathIn(root) }},
		{name: "image values unreadable", path: "images", env: snapshotContainerEnvFrom(os.ReadFile),
			wantFile: func(root string) string { return imagevalues.PathIn(filepath.Join(root, "gastown")) }},
		{name: "secrets manifest unreadable", path: "manifest", env: snapshotContainerEnvFrom(os.ReadFile),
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
			markers: []string{"snapshot-marker-6b2e"}, wantLine: "line 2", env: snapshotContainerEnvFrom(os.ReadFile),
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

// snapshotCommandEnv is the command a test runs: outside a pod, on root's
// fixture town, writing into out, with a pod copy equal to the Mac's file.
func snapshotCommandEnv(root, out string, w io.Writer) townDeployerSnapshotEnv {
	return townDeployerSnapshotEnv{out: out, getenv: func(string) string { return "" },
		findTown: func() (string, error) { return root, nil }, chmod: os.Chmod, write: snapshotWrite, rename: os.Rename, podReadFile: func(_ context.Context, _, path string) ([]byte, error) { return os.ReadFile(path) },
		podList: func(context.Context, string) ([]byte, error) { return []byte(`{"items":[]}`), nil }, w: w}
}

func TestTownDeployerSnapshotWrites(t *testing.T) {
	t.Parallel()
	root, out := snapshotFixture(t), t.TempDir()
	// A directory already under out keeps the 0700 it was made with unless the run sets it.
	if err := os.Mkdir(filepath.Join(out, "gastown"), 0o700); err != nil {
		t.Fatal(err)
	}
	var printed bytes.Buffer
	if err := runTownDeployerSnapshotIn(snapshotCommandEnv(root, out, &printed)); err != nil {
		t.Fatalf("runTownDeployerSnapshotIn: %v", err)
	}
	files, err := deployerSnapshotFiles(root, snapshotContainerEnvFrom(os.ReadFile))
	if err != nil {
		t.Fatalf("deployerSnapshotFiles: %v", err)
	}
	names := slices.Sorted(maps.Keys(files))
	for _, rel := range names {
		path := filepath.Join(out, rel)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stating %s: %v", path, err)
		}
		if string(data) != string(files[rel]) || info.Mode().Perm() != 0o644 {
			t.Errorf("%s holds %q mode %04o, want %q 0644", rel, data, info.Mode().Perm(), files[rel])
		}
	}
	if len(names) != 4 {
		t.Fatalf("wrote %d files, want 4", len(names))
	}
	for _, dir := range []string{"gastown", "settings"} {
		info, err := os.Stat(filepath.Join(out, dir))
		if err != nil {
			t.Fatalf("stating %s: %v", dir, err)
		}
		if info.Mode().Perm() != 0o755 {
			t.Errorf("the snapshot directory %s holds mode %04o, want 0755", dir, info.Mode().Perm())
		}
	}
	writtenData, err := os.ReadFile(filepath.Join(out, imagevalues.PathIn("gastown")))
	if err != nil {
		t.Fatalf("reading the written image values: %v", err)
	}
	written, err := imagevalues.Parse(writtenData)
	if err != nil {
		t.Fatalf("parsing the written image values: %v", err)
	}
	if want := strings.Join(names, "\n") + "\nimages from commit " + written.Commit + "\n"; printed.String() != want {
		t.Errorf("the command printed %q, want the names and the commit %q", printed.String(), want)
	}
}

func TestTownDeployerSnapshotRefuses(t *testing.T) {
	t.Parallel()
	absent := filepath.Join(t.TempDir(), "absent")
	tests := []struct {
		name  string
		edit  func(*townDeployerSnapshotEnv, string) string // returns the text the refusal must name
		calls int                                           // writes the run attempts; -1 skips
	}{
		{"inside a pod", func(e *townDeployerSnapshotEnv, _ string) string {
			e.getenv = func(string) string { return "10.0.0.1" }
			return "refuses inside a pod"
		}, 0},
		{"no --out", func(e *townDeployerSnapshotEnv, _ string) string { e.out = ""; return "needs --out" }, 0},
		{"a relative --out", func(e *townDeployerSnapshotEnv, _ string) string { e.out = "relative/out"; return "is not absolute" }, 0},
		{"an absent --out", func(e *townDeployerSnapshotEnv, _ string) string { e.out = absent; return absent }, 0},
		{"the town cannot be found", func(e *townDeployerSnapshotEnv, _ string) string {
			e.findTown = func() (string, error) { return "", errors.New("no town") }
			return "finding the town root"
		}, 0},
		{"the snapshot refuses", func(e *townDeployerSnapshotEnv, root string) string {
			_ = os.Remove(renderFlagsPathIn(root))
			return "no render has recorded"
		}, 0},
		{"a directory cannot be made", func(e *townDeployerSnapshotEnv, _ string) string {
			p := filepath.Join(e.out, "gastown")
			_ = os.WriteFile(p, nil, 0o644)
			return p
		}, 0},
		{"a directory mode cannot be set", func(e *townDeployerSnapshotEnv, _ string) string {
			e.chmod = func(string, fs.FileMode) error { return errors.New("chmod refused") }
			return "setting the mode of the snapshot directory"
		}, 0},
		{"the pod read fails", func(e *townDeployerSnapshotEnv, root string) string {
			images := imagevalues.PathIn(filepath.Join(root, "gastown"))
			e.podReadFile = func(_ context.Context, _, path string) ([]byte, error) {
				if path == images {
					return nil, errors.New("exec refused")
				}
				return os.ReadFile(path)
			}
			return "reading the image values file"
		}, 0},
		{"the pod read of the settings fails", func(e *townDeployerSnapshotEnv, root string) string {
			settings := config.TownSettingsPath(root)
			e.podReadFile = func(_ context.Context, _, path string) ([]byte, error) {
				if path == settings {
					return nil, errors.New("exec refused")
				}
				return os.ReadFile(path)
			}
			return settings
		}, 0},
		{"a file cannot be written", func(e *townDeployerSnapshotEnv, _ string) string {
			e.write = func(string, []byte) error { return errors.New("disk full") }
			return filepath.Join(e.out, "gastown", secretsManifestRelPath)
		}, -1},
		{"the names cannot be printed", func(e *townDeployerSnapshotEnv, _ string) string {
			e.w = failingDeployerWriter{}
			return "printing the snapshot names"
		}, 4},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := snapshotFixture(t)
			env := snapshotCommandEnv(root, t.TempDir(), &bytes.Buffer{})
			calls := 0
			env.write = func(path string, data []byte) error { calls++; return snapshotWrite(path, data) }
			want := tc.edit(&env, root)
			if err := runTownDeployerSnapshotIn(env); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("runTownDeployerSnapshotIn = %v, want a refusal naming %q", err, want)
			}
			if tc.calls >= 0 && calls != tc.calls {
				t.Errorf("the refusal attempted %d writes, want %d", calls, tc.calls)
			}
		})
	}
}

func TestTownDeployerSnapshotRefusesImageValuesWithoutCommit(t *testing.T) {
	t.Parallel()
	root, out := snapshotFixture(t), t.TempDir()
	imagesPath := imagevalues.PathIn(filepath.Join(root, "gastown"))
	writeTestFile(t, imagesPath, "daemon: registry.test:5000/town/"+imagevalues.DaemonImage+"@sha256:"+strings.Repeat("1", 64)+
		"\npolecat: registry.test:5000/town/"+imagevalues.PolecatImage+"@sha256:"+strings.Repeat("1", 64)+"\n")
	calls := 0
	env := snapshotCommandEnv(root, out, io.Discard)
	env.write = func(string, []byte) error { calls++; return nil }
	err := runTownDeployerSnapshotIn(env)
	if err == nil || !strings.Contains(err.Error(), imagesPath) || !strings.Contains(err.Error(), "no commit") {
		t.Fatalf("runTownDeployerSnapshotIn = %v, want a refusal naming %s and the commit line", err, imagesPath)
	}
	if calls != 0 {
		t.Errorf("the refusal attempted %d writes, want 0", calls)
	}
	entries, readErr := os.ReadDir(out)
	if readErr != nil {
		t.Fatalf("reading --out: %v", readErr)
	}
	if len(entries) != 0 {
		t.Errorf("the refusal left %d entries in --out, want none", len(entries))
	}
}

// TestTownDeployerSnapshotFollowsThePod: a pod copy under another commit is
// written over the Mac copy and snapshotted; an unparsable copy or one under
// the same commit refuses and writes nothing.
func TestTownDeployerSnapshotFollowsThePod(t *testing.T) {
	t.Parallel()
	const localCommit = "0123456789abcdef0123456789abcdef01234567"
	podCommit := "89abcdef0123456789abcdef0123456789abcdef"
	digest := "@sha256:" + strings.Repeat("2", 64)
	podParses := "daemon: registry.test:5000/town/" + imagevalues.DaemonImage + digest +
		"\npolecat: registry.test:5000/town/" + imagevalues.PolecatImage + digest + "\ncommit: " + podCommit + "\n"
	sameCommit := "daemon: registry.test:5000/town/" + imagevalues.DaemonImage + digest +
		"\npolecat: registry.test:5000/town/" + imagevalues.PolecatImage + digest + "\ncommit: " + localCommit + "\n"
	tests := []struct {
		name string
		pod  string
		copy bool
		want []string // the text the refusal must name
		edit func(*townDeployerSnapshotEnv)
	}{
		{"another commit copies the pod file", podParses, true, nil, nil},
		{"the pod's copy does not parse", "daemon: [unclosed\n", false, []string{"does not parse", "copy the pod's file"}, nil},
		{"the same commit with different bytes", sameCommit, false, []string{"same commit", localCommit}, nil},
		{"the Mac copy cannot be written", podParses, false, []string{"writing the Mac image values copy"}, func(e *townDeployerSnapshotEnv) {
			e.write = func(string, []byte) error { return errors.New("disk full") }
		}},
		{"the Mac copy cannot be replaced", podParses, false, []string{"replacing the Mac image values copy"}, func(e *townDeployerSnapshotEnv) {
			e.rename = func(string, string) error { return errors.New("rename refused") }
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, out := snapshotFixture(t), t.TempDir()
			imagesPath := filepath.Join(root, imagevalues.PathIn("gastown"))
			before, err := os.ReadFile(imagesPath)
			if err != nil {
				t.Fatal(err)
			}
			var printed bytes.Buffer
			env := snapshotCommandEnv(root, out, &printed)
			env.podReadFile = func(_ context.Context, _, path string) ([]byte, error) {
				if path == imagesPath {
					return []byte(tc.pod), nil
				}
				return os.ReadFile(path)
			}
			if tc.edit != nil {
				tc.edit(&env)
			}
			if tc.copy {
				if err := runTownDeployerSnapshotIn(env); err != nil {
					t.Fatalf("runTownDeployerSnapshotIn: %v", err)
				}
				for _, path := range []string{imagesPath, filepath.Join(out, imagevalues.PathIn("gastown"))} {
					if got, err := os.ReadFile(path); err != nil || string(got) != tc.pod {
						t.Errorf("%s holds %q, want the pod's bytes (err %v)", path, got, err)
					}
				}
				for _, commit := range []string{localCommit, podCommit} {
					if !strings.Contains(printed.String(), commit) {
						t.Errorf("the output %q does not name commit %s", printed.String(), commit)
					}
				}
				return
			}
			err = runTownDeployerSnapshotIn(env)
			if err == nil || !strings.Contains(err.Error(), imagesPath) {
				t.Fatalf("runTownDeployerSnapshotIn = %v, want a refusal naming %s", err, imagesPath)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not name %q: %v", want, err)
				}
			}
			after, readErr := os.ReadFile(imagesPath)
			if entries, _ := os.ReadDir(out); len(entries) != 0 || readErr != nil || !bytes.Equal(after, before) {
				t.Errorf("the refusal left %d entries in --out or changed the Mac copy, want nothing written", len(entries))
			}
			if _, statErr := os.Stat(imagesPath + ".tmp"); tc.edit == nil && statErr == nil {
				t.Errorf("the refusal wrote the temporary copy %s", imagesPath+".tmp")
			}
		})
	}
}

// TestTownDeployerSnapshotScansThePodsSettings: a name only the pod's
// settings/config.json references is dropped, and one only the host's copy
// references is kept.
func TestTownDeployerSnapshotScansThePodsSettings(t *testing.T) {
	t.Parallel()
	root, out := snapshotFixture(t), t.TempDir()
	writeTestFile(t, config.DaemonEnvPath(root), "HOST_ONLY_NAME=1\nPOD_ONLY_NAME=2\n")
	writeTestFile(t, config.TownSettingsPath(root), "{\"cli_theme\": \"${HOST_ONLY_NAME}\"}\n")
	env := snapshotCommandEnv(root, out, io.Discard)
	env.podReadFile = func(_ context.Context, _, path string) ([]byte, error) {
		if path == config.TownSettingsPath(root) {
			return []byte("{\"cli_theme\": \"${POD_ONLY_NAME}\"}\n"), nil
		}
		return os.ReadFile(path)
	}
	if err := runTownDeployerSnapshotIn(env); err != nil {
		t.Fatalf("runTownDeployerSnapshotIn: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(out, config.DaemonEnvPath("")))
	if err != nil {
		t.Fatalf("reading the snapshot's daemon.env: %v", err)
	}
	if want := "HOST_ONLY_NAME=1\n"; string(got) != want {
		t.Errorf("the snapshot's daemon.env = %q, want %q: the pod's copy drops POD_ONLY_NAME and the host's copy does not drop HOST_ONLY_NAME", got, want)
	}
}

func TestTownDeployerSnapshotFlagReadsRefuseAnUndefinedFlag(t *testing.T) {
	t.Parallel()
	err := runTownDeployerSnapshot(&cobra.Command{}, nil)
	if err == nil || !strings.Contains(err.Error(), "reading --out") {
		t.Fatalf("runTownDeployerSnapshot = %v, want a refusal naming --out", err)
	}
	withOut := &cobra.Command{}
	withOut.Flags().String("out", "", "")
	if err := runTownDeployerSnapshot(withOut, nil); err == nil || !strings.Contains(err.Error(), "reading --kubeconfig") {
		t.Fatalf("runTownDeployerSnapshot = %v, want a refusal naming --kubeconfig", err)
	}
	if townDeployerSnapshotCmd.Flags().Lookup("out") == nil {
		t.Error("gt town deployer snapshot has no --out flag")
	}
	if found := lookupCommand(rootCmd, []string{"town", "deployer", "snapshot"}); found != townDeployerSnapshotCmd {
		t.Errorf("gt town deployer snapshot resolves to %v, want the snapshot command", found)
	}
}

func TestTownDeployerSnapshotHelpStatesTheDirectoryMode(t *testing.T) {
	t.Parallel()
	if long := townDeployerSnapshotCmd.Long; !strings.Contains(long, "0755 on the directories it writes into under --out, ones already there included") {
		t.Errorf("the snapshot help does not state the 0755 directory mode, existing ones included:\n%s", long)
	}
}

// TestTownDeployerSnapshotPodRead: the pod read runs through --kubeconfig, or the default.
func TestTownDeployerSnapshotPodRead(t *testing.T) {
	t.Parallel()
	root := snapshotFixture(t)
	defaultKubeconfig := filepath.Join(root, ".runtime", "overseer", "deployer-ops-current", "gt-deployer-ops.kubeconfig")
	for flag, want := range map[string]string{"": defaultKubeconfig, "/abs/k": "/abs/k"} {
		env := snapshotCommandEnv(root, t.TempDir(), io.Discard)
		env.kubeconfig = flag
		var got string
		env.podReadFile = func(_ context.Context, kubeconfig, path string) ([]byte, error) {
			got = kubeconfig
			return os.ReadFile(path)
		}
		if err := runTownDeployerSnapshotIn(env); err != nil {
			t.Fatalf("runTownDeployerSnapshotIn with --kubeconfig %q: %v", flag, err)
		}
		if got != want {
			t.Errorf("--kubeconfig %q: the pod read ran through %s, want %s", flag, got, want)
		}
	}
}

// TestSnapshotPodReadRunsKubeconfigWithoutContext: kubectl runs with no --context pin.
func TestSnapshotPodReadRunsKubeconfigWithoutContext(t *testing.T) {
	t.Parallel()
	var argv []string
	read := snapshotPodRead(func(cmd *exec.Cmd) error {
		argv = cmd.Args
		return nil
	})
	// A refused read runs nothing, so argv stays nil and the comparison fails.
	_, _ = read(context.Background(), "/abs/k", "/town/gastown/deploy/values/images.yaml")
	want := []string{runnerKubeClient, "--kubeconfig", "/abs/k", "-n", "gt", "exec", "-i", "deploy/daemon", "-c", "daemon", "--", "cat", "--", "/town/gastown/deploy/values/images.yaml"}
	if !slices.Equal(argv, want) {
		t.Errorf("the pod read ran %q, want %q", argv, want)
	}
}

// TestDeployerSnapshotPeopleEaterImage: a recorded people_eater_image that differs from the live pod refuses before any write or Mac copy replace, unless the flag names the recorded image.
func TestDeployerSnapshotPeopleEaterImage(t *testing.T) {
	t.Parallel()
	const recorded, live, older = "registry.example/people-eater@recorded", "registry.example/people-eater@live", "registry.example/people-eater@older"
	pod := func(name, phase, image string) string {
		return `{"metadata":{"name":"` + name + `"},"status":{"phase":"` + phase + `"},"spec":{"containers":[{"name":"` + k8speopleeater.Name + `","image":"` + image + `"}]}}`
	}
	list := func(pods ...string) func(context.Context, string) ([]byte, error) {
		return func(context.Context, string) ([]byte, error) {
			return []byte(`{"items":[` + strings.Join(pods, ",") + `]}`), nil
		}
	}
	tests := []struct {
		name     string
		recorded string
		flag     string
		pods     func(context.Context, string) ([]byte, error)
		wantErr  []string // non-nil: refuse, naming each
	}{
		{"a recorded image differing from the running pod", recorded, "", list(pod("people-eater-abc", "Running", live)), []string{recorded, live, "--people-eater-image", "correct people_eater_image in the daemon pod's render-flags.json and take the snapshot again"}},
		{"the flag equal to the recorded image", recorded, recorded, list(pod("people-eater-abc", "Running", live)), nil},
		{"the flag differing from the recorded image", recorded, live, list(pod("people-eater-abc", "Running", live)), []string{"--people-eater-image", live, recorded}},
		{"finished and running funnel pods with an older image", recorded, "", list(pod("people-eater-funnel-28612345-abc", "Succeeded", older), pod("people-eater-funnel-28612346-def", "Running", older), pod("people-eater-abc", "Running", recorded)), nil},
		{"a recorded image with no people-eater pod", recorded, "", list(pod("people-eater-funnel-28612345-abc", "Running", older)), []string{recorded, "--people-eater-image", "no pending or running people-eater pod"}},
		{"a Pending pod with a differing image", recorded, "", list(pod("people-eater-abc", "Pending", live)), []string{recorded, live}},
		{"a recorded empty value checks nothing", "", "", list(pod("people-eater-abc", "Running", live)), nil},
		{"a people-eater pod with no people-eater container", recorded, "", list(`{"metadata":{"name":"people-eater-abc"},"status":{"phase":"Running"},"spec":{"containers":[{"name":"draft","image":"` + live + `"}]}}`), []string{"people-eater-abc", "container image", recorded}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, out := snapshotFixture(t), t.TempDir()
			if tc.recorded != "" {
				if err := saveRenderFlags(renderFlagsPathIn(root), clusterRenderFlags{namespace: "snapshot-ns", mountedSecrets: []string{"settings-creds"}, mountedSecretsGiven: true, peopleEaterImage: tc.recorded}); err != nil {
					t.Fatalf("writing the recorded flags: %v", err)
				}
			}
			imagesPath := filepath.Join(root, imagevalues.PathIn("gastown"))
			env := snapshotCommandEnv(root, out, io.Discard)
			env.peopleImage, env.podList = tc.flag, tc.pods
			env.podReadFile = func(_ context.Context, _, path string) ([]byte, error) {
				if path == imagesPath {
					return []byte("daemon: registry.test:5000/town/" + imagevalues.DaemonImage + "@sha256:" + strings.Repeat("2", 64) + "\npolecat: registry.test:5000/town/" + imagevalues.PolecatImage + "@sha256:" + strings.Repeat("2", 64) + "\ncommit: 89abcdef0123456789abcdef0123456789abcdef\n"), nil
				}
				return os.ReadFile(path)
			}
			calls := 0
			env.write = func(path string, data []byte) error { calls++; return snapshotWrite(path, data) }
			err := runTownDeployerSnapshotIn(env)
			if tc.wantErr == nil && (err != nil || calls != 5) {
				t.Fatalf("runTownDeployerSnapshotIn = %v, %d writes; want nil and 5", err, calls)
			}
			if tc.wantErr == nil {
				return
			}
			if err == nil {
				t.Fatalf("runTownDeployerSnapshotIn = nil, want a refusal naming %q", tc.wantErr)
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not name %q: %v", want, err)
				}
			}
			if calls != 0 {
				t.Errorf("the refusal attempted %d writes, want none", calls)
			}
		})
	}
}

func TestDeployerSnapshotPeopleEaterFlagAndRecord(t *testing.T) {
	t.Parallel()
	if townDeployerSnapshotCmd.Flags().Lookup("people-eater-image") == nil {
		t.Fatal("gt town deployer snapshot has no --people-eater-image flag")
	}
	cmd := &cobra.Command{}
	cmd.Flags().String("out", "", "")
	cmd.Flags().String("kubeconfig", "", "")
	if err := runTownDeployerSnapshot(cmd, nil); err == nil || !strings.Contains(err.Error(), "reading --people-eater-image") {
		t.Fatalf("runTownDeployerSnapshot = %v, want a refusal naming --people-eater-image", err)
	}
	if err := snapshotPeopleEaterImage([]byte("{"), "", snapshotPodItems{}); err == nil || !strings.Contains(err.Error(), "decoding the recorded flags") {
		t.Fatalf("snapshotPeopleEaterImage = %v, want a refusal naming the decoding", err)
	}
}

func TestDeployerSnapshotRefusesARunningRoll(t *testing.T) {
	t.Parallel()
	pod := func(name, phase string) string {
		return `{"metadata":{"name":"` + name + `"},"status":{"phase":"` + phase + `"}}`
	}
	list := func(pods ...string) func() ([]byte, error) {
		return func() ([]byte, error) { return []byte(`{"items":[` + strings.Join(pods, ",") + `]}`), nil }
	}
	tests := []struct {
		name      string
		list      func() ([]byte, error)
		wantPod   string
		wantPhase string
		wantErr   string
	}{
		{"a Running gt-update pod", list(pod("gt-update-abc123", "Running")), "gt-update-abc123", "Running", ""},
		{"a Pending gt-update pod", list(pod("gt-update-def456", "Pending")), "gt-update-def456", "Pending", ""},
		{"a Completed gt-update pod", list(pod("gt-update-ghi789", "Succeeded")), "", "", ""},
		{"another Running pod", list(pod("daemon-0", "Running")), "", "", ""},
		{"a list error", func() ([]byte, error) { return nil, errors.New("list refused") }, "", "", "listing the pods in namespace gt"},
		{"an unparseable list", func() ([]byte, error) { return []byte("{"), nil }, "", "", "does not parse"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, out := snapshotFixture(t), t.TempDir()
			calls := 0
			var kubeconfig string
			env := snapshotCommandEnv(root, out, io.Discard)
			env.podList = func(_ context.Context, kube string) ([]byte, error) { kubeconfig = kube; return tc.list() }
			env.write = func(path string, data []byte) error { calls++; return snapshotWrite(path, data) }
			err := runTownDeployerSnapshotIn(env)
			wantKube := filepath.Join(root, ".runtime", "overseer", "deployer-ops-current", "gt-deployer-ops.kubeconfig")
			if kubeconfig != wantKube {
				t.Errorf("the pod list ran through kubeconfig %q, want %q", kubeconfig, wantKube)
			}
			if tc.wantPod != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantPod) || !strings.Contains(err.Error(), tc.wantPhase) {
					t.Fatalf("runTownDeployerSnapshotIn = %v, want a refusal naming %s in %s", err, tc.wantPod, tc.wantPhase)
				}
			} else if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("runTownDeployerSnapshotIn = %v, want a refusal naming %q", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("runTownDeployerSnapshotIn = %v, want the snapshot to write", err)
			}
			entries, readErr := os.ReadDir(out)
			if readErr != nil {
				t.Fatalf("reading --out: %v", readErr)
			}
			if tc.wantPod != "" || tc.wantErr != "" {
				if calls != 0 || len(entries) != 0 {
					t.Errorf("the refusal attempted %d writes and left %d entries in --out, want none", calls, len(entries))
				}
			} else if calls != 4 || len(entries) == 0 {
				t.Errorf("the snapshot attempted %d writes and left %d entries, want 4 writes and files in --out", calls, len(entries))
			}
		})
	}
	t.Run("the kubectl call lists namespace gt pods", func(t *testing.T) {
		t.Parallel()
		var argv []string
		_, _ = snapshotPodList(func(cmd *exec.Cmd) error { argv = cmd.Args; return nil })(context.Background(), "/abs/k")
		want := []string{runnerKubeClient, "--kubeconfig", "/abs/k", "-n", "gt", "get", "pods", "-o", "json"}
		if !slices.Equal(argv, want) {
			t.Errorf("the pod list ran %q, want %q", argv, want)
		}
	})
}
