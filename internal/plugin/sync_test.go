package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

// fakeHistory stands in for the sync source's git history. commit records
// every file under dir at its current content, as `git add -A && git commit`
// would; a fakeHistory that never committed reads as a source with no
// history, which the guard treats as fail-closed.
type fakeHistory struct {
	hist blobHistory
}

func (h *fakeHistory) commit(t *testing.T, dir string) {
	t.Helper()
	if h.hist == nil {
		h.hist = blobHistory{}
	}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if h.hist[rel] == nil {
			h.hist[rel] = map[string]bool{}
		}
		h.hist[rel][gitBlobID(data)] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (h *fakeHistory) source(string) (blobHistory, string) { return h.hist, "" }

// helper to create a plugin directory with a plugin.md and optional extra files.
func createTestPlugin(t *testing.T, dir, name, content string, extras map[string]string) {
	t.Helper()
	pluginDir := filepath.Join(dir, name)
	if err := os.MkdirAll(pluginDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.md"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	for fname, fcontent := range extras {
		if err := os.WriteFile(filepath.Join(pluginDir, fname), []byte(fcontent), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSyncPlugins_CopiesNew(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}

	createTestPlugin(t, srcDir, "my-plugin", "+++\nname = \"my-plugin\"\n+++\ndo stuff", nil)

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Copied) != 1 || result.Copied[0] != "my-plugin" {
		t.Errorf("expected 1 copied plugin, got %v", result.Copied)
	}

	// Verify file exists at target
	if _, err := os.Stat(filepath.Join(dstDir, "my-plugin", "plugin.md")); err != nil {
		t.Errorf("plugin.md not copied: %v", err)
	}
}

func TestSyncPlugins_SkipsUpToDate(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}

	content := "+++\nname = \"my-plugin\"\n+++\ndo stuff"
	createTestPlugin(t, srcDir, "my-plugin", content, nil)
	createTestPlugin(t, dstDir, "my-plugin", content, nil)

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Skipped) != 1 {
		t.Errorf("expected 1 skipped plugin, got %v", result.Skipped)
	}
	if len(result.Copied) != 0 {
		t.Errorf("expected 0 copied, got %v", result.Copied)
	}
}

func TestSyncPlugins_UpdatesChanged(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}

	// The runtime copy holds v1, which the source repo once held: an older
	// copy, so the sync may replace it.
	createTestPlugin(t, srcDir, "my-plugin", "+++\nname = \"my-plugin\"\n+++\nv1 instructions", nil)
	hist.commit(t, srcDir)
	createTestPlugin(t, srcDir, "my-plugin", "+++\nname = \"my-plugin\"\n+++\nv2 instructions", nil)
	hist.commit(t, srcDir)
	createTestPlugin(t, dstDir, "my-plugin", "+++\nname = \"my-plugin\"\n+++\nv1 instructions", nil)

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Copied) != 1 {
		t.Errorf("expected 1 copied plugin, got %v", result.Copied)
	}

	// Verify target has new content
	data, err := os.ReadFile(filepath.Join(dstDir, "my-plugin", "plugin.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "+++\nname = \"my-plugin\"\n+++\nv2 instructions" {
		t.Errorf("content not updated: %s", data)
	}
}

func TestSyncPlugins_CopiesExtraFiles(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}

	createTestPlugin(t, srcDir, "my-plugin", "+++\nname = \"my-plugin\"\n+++\nstuff",
		map[string]string{"run.sh": "echo hi"})

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Copied) != 1 {
		t.Errorf("expected 1 copied, got %v", result.Copied)
	}

	// Verify run.sh was copied
	data, err := os.ReadFile(filepath.Join(dstDir, "my-plugin", "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "echo hi" {
		t.Errorf("run.sh content wrong: %s", data)
	}

	// Verify the file mode is preserved (createTestPlugin writes extras
	// 0600, not the 0644 a fresh file would get); an executable bit rides
	// the same srcInfo.Mode() copy. Skip on Windows where permission bits
	// aren't meaningful.
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dstDir, "my-plugin", "run.sh"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("run.sh mode = %v, want 0600 preserved from the source", info.Mode().Perm())
		}
	}
}

func TestSyncPlugins_CleanRemovesExtra(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}

	// old-plugin was retired from the repo: its runtime copy matches what
	// the repo once held, so --clean may remove it.
	createTestPlugin(t, srcDir, "keep-me", "+++\nname = \"keep-me\"\n+++\nkeep", nil)
	createTestPlugin(t, srcDir, "old-plugin", "+++\nname = \"old-plugin\"\n+++\nold", nil)
	hist.commit(t, srcDir)
	if err := os.RemoveAll(filepath.Join(srcDir, "old-plugin")); err != nil {
		t.Fatal(err)
	}
	hist.commit(t, srcDir)
	createTestPlugin(t, dstDir, "keep-me", "+++\nname = \"keep-me\"\n+++\nkeep", nil)
	createTestPlugin(t, dstDir, "old-plugin", "+++\nname = \"old-plugin\"\n+++\nold", nil)

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{Clean: true}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Removed) != 1 || result.Removed[0] != "old-plugin" {
		t.Errorf("expected old-plugin removed, got %v", result.Removed)
	}

	// Verify old plugin was removed
	if _, err := os.Stat(filepath.Join(dstDir, "old-plugin")); !os.IsNotExist(err) {
		t.Error("old-plugin should have been removed")
	}
}

func TestSyncPlugins_NoCleanKeepsExtra(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}

	createTestPlugin(t, srcDir, "new-plugin", "+++\nname = \"new-plugin\"\n+++\nnew", nil)
	createTestPlugin(t, dstDir, "old-plugin", "+++\nname = \"old-plugin\"\n+++\nold", nil)

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Removed) != 0 {
		t.Errorf("expected 0 removed (clean=false), got %v", result.Removed)
	}

	// Verify old plugin still exists
	if _, err := os.Stat(filepath.Join(dstDir, "old-plugin", "plugin.md")); err != nil {
		t.Error("old-plugin should still exist when clean=false")
	}
}

func TestSyncPlugins_IgnoresNonPluginDirs(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}

	// Create a directory without plugin.md — should be ignored
	notPlugin := filepath.Join(srcDir, "not-a-plugin")
	if err := os.MkdirAll(notPlugin, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(notPlugin, "README.md"), []byte("hi"), 0644); err != nil {
		t.Fatal(err)
	}

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Copied) != 0 {
		t.Errorf("expected 0 copied (no valid plugins), got %v", result.Copied)
	}
}

func TestDetectDrift_NoDrift(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	content := "+++\nname = \"stable\"\n+++\nstuff"
	createTestPlugin(t, srcDir, "stable", content, nil)
	createTestPlugin(t, dstDir, "stable", content, nil)

	report, err := DetectDrift(srcDir, dstDir)
	if err != nil {
		t.Fatal(err)
	}
	if report.HasDrift() {
		t.Error("expected no drift")
	}
}

func TestDetectDrift_ContentDiffers(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	createTestPlugin(t, srcDir, "changed", "+++\nname = \"changed\"\n+++\nv2", nil)
	createTestPlugin(t, dstDir, "changed", "+++\nname = \"changed\"\n+++\nv1", nil)

	report, err := DetectDrift(srcDir, dstDir)
	if err != nil {
		t.Fatal(err)
	}
	if !report.HasDrift() {
		t.Error("expected drift")
	}
	if len(report.Drifted) != 1 || report.Drifted[0].Name != "changed" {
		t.Errorf("expected changed in drifted, got %v", report.Drifted)
	}
}

func TestDetectDrift_MissingFromTarget(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	createTestPlugin(t, srcDir, "new-one", "+++\nname = \"new-one\"\n+++\nnew", nil)

	report, err := DetectDrift(srcDir, dstDir)
	if err != nil {
		t.Fatal(err)
	}
	if !report.HasDrift() {
		t.Error("expected drift")
	}
	if len(report.Missing) != 1 || report.Missing[0] != "new-one" {
		t.Errorf("expected new-one missing, got %v", report.Missing)
	}
}

func TestDetectDrift_ExtraInTarget(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	createTestPlugin(t, dstDir, "orphan", "+++\nname = \"orphan\"\n+++\nold", nil)

	report, err := DetectDrift(srcDir, dstDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Extra) != 1 || report.Extra[0] != "orphan" {
		t.Errorf("expected orphan in extra, got %v", report.Extra)
	}
	// An extra is drift: a caller that reads "up to date" over a plugin the
	// source retired is how <town>/plugins/seat-refill kept dispatching
	// after its source directory was deleted (gt-bw1wo).
	if !report.HasDrift() {
		t.Error("expected HasDrift true for a runtime plugin the source does not have")
	}
}

// driftOf is DetectDrift over two plugin roots, failing the test on error.
func driftOf(t *testing.T, srcDir, dstDir string) *DriftReport {
	t.Helper()
	report, err := DetectDrift(srcDir, dstDir)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

// writeDriftFile writes content to path, creating its parent directories.
func writeDriftFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A runtime copy holding a build the source lacks is in sync: only bin/ differs.
func TestDriftHashIgnoresBin(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	manifest := "+++\nname = \"p\"\n+++\n"
	createTestPlugin(t, srcDir, "p", manifest, nil)
	writePluginBinary(t, dstDir, "p", manifest, "built")

	if report := driftOf(t, srcDir, dstDir); report.HasDrift() {
		t.Errorf("HasDrift = true, Drifted = %v; want a bin-only difference in sync", report.Drifted)
	}
}

// A differing file outside bin/ is drift even when bin/ matches.
func TestDriftHashIgnoresBinOutsideFileStillHashed(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	writePluginBinary(t, srcDir, "p", "+++\nname = \"p\"\n+++\nv2", "same")
	writePluginBinary(t, dstDir, "p", "+++\nname = \"p\"\n+++\nv1", "same")

	if report := driftOf(t, srcDir, dstDir); len(report.Drifted) != 1 || report.Drifted[0].Name != "p" {
		t.Errorf("Drifted = %v, want p", report.Drifted)
	}
}

// Only the bin directly under a plugin is skipped: a bin nested deeper is hashed.
func TestDriftHashIgnoresBinNestedBinStillHashed(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	manifest := "+++\nname = \"p\"\n+++\n"
	createTestPlugin(t, srcDir, "p", manifest, nil)
	createTestPlugin(t, dstDir, "p", manifest, nil)
	writeDriftFile(t, filepath.Join(srcDir, "p", "sub", "bin", "x"), "a")
	writeDriftFile(t, filepath.Join(dstDir, "p", "sub", "bin", "x"), "b")

	if report := driftOf(t, srcDir, dstDir); len(report.Drifted) != 1 || report.Drifted[0].Name != "p" {
		t.Errorf("Drifted = %v, want p", report.Drifted)
	}
}

// A file driftHash cannot read empties the source hash, so the plugin reads as
// drift rather than as in sync.
func TestDriftHashIgnoresBinUnreadableFileReadsAsDrift(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	manifest := "+++\nname = \"p\"\n+++\n"
	createTestPlugin(t, srcDir, "p", manifest, nil)
	createTestPlugin(t, dstDir, "p", manifest, nil)
	if err := os.Symlink("missing", filepath.Join(srcDir, "p", "dangling")); err != nil {
		t.Fatal(err)
	}

	if report := driftOf(t, srcDir, dstDir); len(report.Drifted) != 1 || report.Drifted[0].SourceHash != "" {
		t.Errorf("Drifted = %v, want p with an empty source hash", report.Drifted)
	}
}

// A directory driftHash cannot walk empties the hash, so the plugin reads as
// drift. A missing directory fails the walk at its root for any user, root
// included, so the row needs no chmod and no skip.
func TestDriftHashIgnoresBinMissingDirReadsEmpty(t *testing.T) {
	t.Parallel()
	if got := driftHash(filepath.Join(t.TempDir(), "absent")); got != "" {
		t.Errorf("driftHash(missing dir) = %q, want the empty hash", got)
	}
}

// buildCall is one call a fake build-checkout resolver received.
type buildCall struct{ townRoot, rig, rev string }

// fakeBuild is a BuildCheckoutFunc that records each call in calls and answers
// with checkout and err.
func fakeBuild(checkout string, err error, calls *[]buildCall) BuildCheckoutFunc {
	return func(_ context.Context, townRoot, rig, rev string) (string, error) {
		*calls = append(*calls, buildCall{townRoot, rig, rev})
		return checkout, err
	}
}

// The source is <checkout>/plugins, asked of the gastown rig at the bare repo's
// main (rev ""), and the rule names the build checkout.
func TestFindGastownSource_ReadsPluginsUnderBuildCheckout(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	checkout := filepath.Join(townRoot, ".runtime", "build-src", "gastown")
	var calls []buildCall

	got, err := FindGastownSource(context.Background(), townRoot, fakeBuild(checkout, nil, &calls))
	if err != nil {
		t.Fatalf("FindGastownSource() error = %v", err)
	}
	if want := filepath.Join(checkout, "plugins"); got.Dir != want {
		t.Errorf("FindGastownSource().Dir = %q, want %q", got.Dir, want)
	}
	if got.Rule != "gastown build checkout" {
		t.Errorf("FindGastownSource().Rule = %q, want %q", got.Rule, "gastown build checkout")
	}
	if want := []buildCall{{townRoot, "gastown", ""}}; !reflect.DeepEqual(calls, want) {
		t.Errorf("build calls = %v, want %v", calls, want)
	}
}

// A resolver error fails the lookup and names the error. A legacy
// mayor/rig checkout with plugins is left unread: there is no fallback.
func TestFindGastownSource_ResolverErrorFailsWithNoFallback(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	legacy := filepath.Join(townRoot, "gastown", "mayor", "rig", "plugins", "legacy")
	if err := os.MkdirAll(legacy, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "plugin.md"), []byte("+++\nname = \"legacy\"\n+++\n"), 0644); err != nil {
		t.Fatal(err)
	}
	errBuild := errors.New("bare repo missing")
	var calls []buildCall

	got, err := FindGastownSource(context.Background(), townRoot, fakeBuild("", errBuild, &calls))
	if !errors.Is(err, errBuild) {
		t.Fatalf("FindGastownSource() error = %v, want it to wrap %v", err, errBuild)
	}
	if got.Dir != "" {
		t.Errorf("FindGastownSource().Dir = %q after a resolver error, want no source", got.Dir)
	}
}

// Without a resolver the source cannot be found, so the lookup refuses rather
// than reading any directory.
func TestFindGastownSource_NilResolverIsAnError(t *testing.T) {
	t.Parallel()
	if _, err := FindGastownSource(context.Background(), t.TempDir(), nil); err == nil {
		t.Error("FindGastownSource(nil resolver) error = nil, want error")
	}
}

// gt-o848l: a runtime edit the repo never held (2026-09-18: the mayor's
// CHECK_ONLY safety default in compactor-dog/run.sh) must survive a sync
// instead of being silently replaced by the destructive repo default.
func TestSyncPlugins_ProtectsRuntimeEdit(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}
	createTestPlugin(t, srcDir, "compactor", "+++\nname = \"compactor\"\n+++\n", map[string]string{"run.sh": "MODE=flatten\n"})
	hist.commit(t, srcDir)
	createTestPlugin(t, dstDir, "compactor", "+++\nname = \"compactor\"\n+++\n", map[string]string{"run.sh": "MODE=check-only # hand edit\n"})

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Copied) != 0 {
		t.Errorf("copied %v over a runtime edit", result.Copied)
	}
	if want := map[string][]string{"compactor": {"run.sh"}}; !reflect.DeepEqual(result.Protected, want) {
		t.Errorf("Protected = %v, want %v", result.Protected, want)
	}
	data, _ := os.ReadFile(filepath.Join(dstDir, "compactor", "run.sh"))
	if string(data) != "MODE=check-only # hand edit\n" {
		t.Errorf("runtime edit was overwritten: %q", data)
	}
}

// A file that exists only in the runtime copy (copyDir replaces the whole
// directory) is a runtime edit too.
func TestSyncPlugins_ProtectsRuntimeOnlyFile(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}
	createTestPlugin(t, srcDir, "p", "+++\nname = \"p\"\n+++\nv2", nil)
	hist.commit(t, srcDir)
	createTestPlugin(t, dstDir, "p", "+++\nname = \"p\"\n+++\nv2", map[string]string{"local.env": "X=1\n"})

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string][]string{"p": {"local.env"}}; !reflect.DeepEqual(result.Protected, want) {
		t.Errorf("Protected = %v, want %v", result.Protected, want)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "p", "local.env")); err != nil {
		t.Errorf("runtime-only file was deleted: %v", err)
	}
}

// A rebuilt plugin binary is a build artifact, not a runtime edit: plugin.md
// names the path the runner execs, so the source's newer copy replaces the
// runtime one instead of protecting it (gt-tpg0p.3).
func TestSyncPlugins_ReplacesARebuiltBinary(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}
	manifest := "+++\nname = \"p\"\n\n[execution]\ntype = \"script\"\nbinary = \"bin/p\"\n+++\n"
	writePluginBinary(t, srcDir, "p", manifest, "rebuilt")
	hist.commit(t, srcDir)
	writePluginBinary(t, dstDir, "p", manifest, "shipped")

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Copied, []string{"p"}) || len(result.Protected) != 0 {
		t.Errorf("Copied = %v, Protected = %v; want p copied", result.Copied, result.Protected)
	}
	data, _ := os.ReadFile(filepath.Join(dstDir, "p", "bin", "p"))
	if string(data) != "rebuilt" {
		t.Errorf("runtime binary = %q, want the rebuilt copy", data)
	}
}

// The exemption is the declared binary alone: a differing file beside it is
// still an operator edit.
func TestSyncPlugins_ProtectsAFileBesideTheBinary(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}
	manifest := "+++\nname = \"p\"\n\n[execution]\ntype = \"script\"\nbinary = \"bin/p\"\n+++\n"
	writePluginBinary(t, srcDir, "p", manifest, "same")
	hist.commit(t, srcDir)
	writePluginBinary(t, dstDir, "p", manifest, "same")
	if err := os.WriteFile(filepath.Join(dstDir, "p", "bin", "helper"), []byte("hand written\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string][]string{"p": {"bin/helper"}}; !reflect.DeepEqual(result.Protected, want) {
		t.Errorf("Protected = %v, want %v", result.Protected, want)
	}
}

// An unbuilt source names a binary it does not carry yet. That binary is a
// build output, not an edit, so the plugin is copied with nothing protected and
// the carry keeps the runtime binary: the plugin keeps its entry point (gt-0wbp2t).
func TestSyncPlugins_KeepsTheBinaryAnUnbuiltSourceLacks(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}
	manifest := "+++\nname = \"p\"\n\n[execution]\ntype = \"script\"\nbinary = \"bin/p\"\n+++\n"
	createTestPlugin(t, srcDir, "p", manifest, nil)
	hist.commit(t, srcDir)
	writePluginBinary(t, dstDir, "p", manifest, "shipped")

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Copied, []string{"p"}) || len(result.Protected) != 0 {
		t.Errorf("Copied = %v, Protected = %v; want p copied with nothing protected", result.Copied, result.Protected)
	}
	data, _ := os.ReadFile(filepath.Join(dstDir, "p", "bin", "p"))
	if string(data) != "shipped" {
		t.Errorf("runtime binary = %q, want it kept", data)
	}
}

// The runner also prefers the per-OS build, bin/<os>-<arch>/<name>, over the
// declared path. An unbuilt source carries neither, so the runtime copy's
// per-OS build is a build output too and is kept with nothing protected.
func TestSyncPlugins_KeepsThePerOSBuildAnUnbuiltSourceLacks(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}
	manifest := "+++\nname = \"p\"\n\n[execution]\ntype = \"script\"\nbinary = \"bin/p\"\n+++\n"
	createTestPlugin(t, srcDir, "p", manifest, nil)
	hist.commit(t, srcDir)
	writePluginBinary(t, dstDir, "p", manifest, "shipped")
	perOS := filepath.Join(dstDir, "p", "bin", "linux-arm64")
	if err := os.MkdirAll(perOS, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(perOS, "p"), []byte("per-os shipped"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Copied, []string{"p"}) || len(result.Protected) != 0 {
		t.Errorf("Copied = %v, Protected = %v; want p copied with nothing protected", result.Copied, result.Protected)
	}
	for rel, want := range map[string]string{"bin/p": "shipped", "bin/linux-arm64/p": "per-os shipped"} {
		data, err := os.ReadFile(filepath.Join(dstDir, "p", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != want {
			t.Errorf("runtime %s = %q, want it kept as %q", rel, data, want)
		}
	}
}

// isBuildOutputOf accepts the declared binary and its per-OS build beside it.
func TestIsBuildOutputOfDeclaredAndPerOSBuild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		binary, rel string
	}{
		{"bin/p", "bin/p"},
		{"bin/p", "bin/linux-arm64/p"},
		{"p", "p"},
		{"p", "linux-arm64/p"},
	} {
		if !isBuildOutputOf(tc.binary, tc.rel) {
			t.Errorf("isBuildOutputOf(%q, %q) = false, want true", tc.binary, tc.rel)
		}
	}
}

// A file beside the binary is an operator edit, not a build output.
func TestIsBuildOutputOfFileBesideTheBinary(t *testing.T) {
	t.Parallel()
	if isBuildOutputOf("bin/p", "bin/helper") {
		t.Error(`isBuildOutputOf("bin/p", "bin/helper") = true, want false`)
	}
}

// A binary that leaves the plugin directory with a leading ../ names no build
// output, even beside a rel that would match a binary inside bin/.
func TestIsBuildOutputOfBinaryWithLeadingDotDot(t *testing.T) {
	t.Parallel()
	if isBuildOutputOf("../bin/p", "bin/linux-arm64/p") {
		t.Error(`isBuildOutputOf("../bin/p", "bin/linux-arm64/p") = true, want false`)
	}
}

// A binary that is not a clean path is refused even though its cleaned form,
// bin/p, would match the rel: only the binary's own check refuses it here.
func TestIsBuildOutputOfBinaryNotClean(t *testing.T) {
	t.Parallel()
	if isBuildOutputOf("bin/../bin/p", "bin/linux-arm64/p") {
		t.Error(`isBuildOutputOf("bin/../bin/p", "bin/linux-arm64/p") = true, want false`)
	}
}

// A per-OS directory name is letters and digits joined by one dash; a name
// with two dashes is not an os-arch build directory.
func TestIsBuildOutputOfOSArchWithTwoDashes(t *testing.T) {
	t.Parallel()
	if isBuildOutputOf("bin/p", "bin/linux-arm-64/p") {
		t.Error(`isBuildOutputOf("bin/p", "bin/linux-arm-64/p") = true, want false`)
	}
}

// A rel that climbs with .. and comes back into bin/ is not a clean path inside
// the plugin directory, so it is no build output.
func TestIsBuildOutputOfPathLeavingBin(t *testing.T) {
	t.Parallel()
	if isBuildOutputOf("bin/p", "bin/../bin/linux-arm64/p") {
		t.Error(`isBuildOutputOf("bin/p", "bin/../bin/linux-arm64/p") = true, want false`)
	}
}

// writePluginBinary writes a plugin whose plugin.md declares bin/<name>, and
// that binary with the given content.
func writePluginBinary(t *testing.T, dir, name, manifest, binary string) {
	t.Helper()
	binDir := filepath.Join(dir, name, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name, "plugin.md"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, name), []byte(binary), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSyncPluginsWithOptions_ForceOverwritesRuntimeEdit(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}
	createTestPlugin(t, srcDir, "p", "+++\nname = \"p\"\n+++\nrepo", nil)
	hist.commit(t, srcDir)
	createTestPlugin(t, dstDir, "p", "+++\nname = \"p\"\n+++\nhand edit", nil)

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{Force: true}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Copied) != 1 || len(result.Protected) != 0 {
		t.Errorf("Copied = %v, Protected = %v; want p copied under --force", result.Copied, result.Protected)
	}
}

// Without git history the guard cannot tell an older copy from an edit, so
// it fails closed: drifted plugins are protected, new ones still copy.
func TestSyncPlugins_NoHistoryFailsClosed(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}
	createTestPlugin(t, srcDir, "drifted", "+++\nname = \"drifted\"\n+++\nv2", nil)
	createTestPlugin(t, srcDir, "fresh", "+++\nname = \"fresh\"\n+++\nnew", nil)
	createTestPlugin(t, dstDir, "drifted", "+++\nname = \"drifted\"\n+++\nv1", nil)

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := result.Protected["drifted"]; !ok {
		t.Errorf("drifted plugin not protected without history: %+v", result)
	}
	if !reflect.DeepEqual(result.Copied, []string{"fresh"}) {
		t.Errorf("Copied = %v, want [fresh]", result.Copied)
	}
}

// --clean must not delete a runtime-only plugin the repo never held.
func TestSyncPlugins_CleanProtectsRuntimeOnlyPlugin(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	hist := &fakeHistory{}
	createTestPlugin(t, srcDir, "keep-me", "+++\nname = \"keep-me\"\n+++\nkeep", nil)
	hist.commit(t, srcDir)
	createTestPlugin(t, dstDir, "keep-me", "+++\nname = \"keep-me\"\n+++\nkeep", nil)
	createTestPlugin(t, dstDir, "local-only", "+++\nname = \"local-only\"\n+++\nmine", nil)

	result, err := syncPlugins(srcDir, dstDir, SyncOptions{Clean: true}, hist.source)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Removed) != 0 {
		t.Errorf("removed %v, a plugin the repo never held", result.Removed)
	}
	if _, ok := result.Protected["local-only"]; !ok {
		t.Errorf("local-only not protected: %+v", result)
	}
}

// The dry-run preview and the real sync share one guard (editGuard); this pins
// that for every option mix the preview names exactly the plugins the run
// protects, so a future edit to one cannot silently split them.
func TestProtectedEdits_MatchesSyncPlugins(t *testing.T) {
	t.Parallel()
	for _, opts := range []SyncOptions{{}, {Clean: true}, {Force: true}, {Clean: true, Force: true}} {
		srcDir := t.TempDir()
		dstDir := t.TempDir()
		hist := &fakeHistory{}
		createTestPlugin(t, srcDir, "edited", "+++\nname = \"edited\"\n+++\n", map[string]string{"run.sh": "repo\n"})
		createTestPlugin(t, srcDir, "stale", "+++\nname = \"stale\"\n+++\nv2", nil)
		hist.commit(t, srcDir)
		createTestPlugin(t, dstDir, "edited", "+++\nname = \"edited\"\n+++\n", map[string]string{"run.sh": "hand edit\n"})
		createTestPlugin(t, dstDir, "stale", "+++\nname = \"stale\"\n+++\nv1", nil)
		createTestPlugin(t, dstDir, "gone", "+++\nname = \"gone\"\n+++\nlocal only", nil)

		report, err := DetectDrift(srcDir, dstDir)
		if err != nil {
			t.Fatal(err)
		}
		preview, err := protectedEdits(srcDir, dstDir, report, opts, hist.source)
		if err != nil {
			t.Fatal(err)
		}
		result, err := syncPlugins(srcDir, dstDir, opts, hist.source)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(preview, result.Protected) {
			t.Errorf("opts %+v: preview protects %v, sync protects %v", opts, preview, result.Protected)
		}
	}
}
