//go:build integration

package makegate

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	// The installer's packages run in the make child; this import keys the cache on them.
	_ "github.com/steveyegge/gastown/internal/binaryinstall"
)

// runInstallLocal runs make install-local under a throwaway HOME, with a stale
// gt at stale (relative to HOME) and INSTALL_DIR at installDir (relative to
// HOME). It returns HOME and make's output. Every path is under t.TempDir.
// The build and source checks are declared up to date, and INSTALL_GT_SIGN_DIR
// names a directory never created, so the installer signs ad hoc (gt-ykots).
func runInstallLocal(t *testing.T, stale, installDir string) (home, out string) {
	t.Helper()
	root := repoRoot(t)
	// make reads these in the child, which the test cache cannot see; reading
	// them here declares them as inputs.
	makefileText(t, root)
	if _, err := os.ReadFile(filepath.Join(root, "cmd", "install-binary", "main.go")); err != nil {
		t.Fatalf("read cmd/install-binary/main.go: %v", err)
	}
	base := t.TempDir()
	// The installer leaves the binary OS-immutable (gt-vya0s), which blocks the
	// TempDir removal. Cleanups run last in, first out, so this runs first. The
	// absent one of chflags (Linux) and chattr (macOS) fails harmlessly.
	t.Cleanup(func() {
		_ = exec.Command("chflags", "-R", "nouchg", base).Run()
		_ = exec.Command("chattr", "-R", "-i", base).Run()
	})
	home = filepath.Join(base, "home")
	build := filepath.Join(base, "build")
	for _, dir := range []string{filepath.Join(home, "go", "bin"), filepath.Join(home, "bin"), filepath.Join(home, ".local", "bin"), build} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(filepath.Join(build, "gt"), []byte("#!/bin/sh\necho stub-gt\n"), 0o755); err != nil {
		t.Fatalf("write stub build output: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, stale), []byte("STALE-GO-INSTALL\n"), 0o755); err != nil {
		t.Fatalf("write stale %s: %v", stale, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), makeTestTimeout)
	defer cancel()
	// The build and module caches are HOME-relative by default, so go env names them.
	caches, err := exec.Command("go", "env", "GOCACHE", "GOMODCACHE").Output()
	dirs := strings.Split(strings.TrimSpace(string(caches)), "\n")
	if err != nil || len(dirs) != 2 {
		t.Fatalf("go env GOCACHE GOMODCACHE: err %v, %d lines", err, len(dirs))
	}
	cmd := exec.CommandContext(ctx, "make", "-C", root, "--no-print-directory",
		"-o", "check-up-to-date", "-o", "check-forward-only", "-o", "build",
		"install-local", "INSTALL_DIR="+filepath.Join(home, installDir), "BUILD_DIR="+build)
	cmd.Env = installLocalEnv(os.Getenv("PATH"), dirs[0], dirs[1], home,
		filepath.Join(home, "no-signing-material"))
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("make install-local: %v\n%s", err, raw)
	}
	return home, string(raw)
}

// TestIntegrationInstallLocalKeepsItsOwnOutput installs into $HOME/go/bin, the
// first path of the stale-shadow list. The new binary must stay, and the
// cleanup must not name it for removal (gt-tqxdd).
func TestIntegrationInstallLocalKeepsItsOwnOutput(t *testing.T) {
	t.Parallel()
	home, out := runInstallLocal(t, "go/bin/gt", "go/bin")
	installed := filepath.Join(home, "go", "bin", "gt")
	if got, err := os.ReadFile(installed); err != nil || !strings.Contains(string(got), "stub-gt") {
		t.Errorf("installed gt = %q, %v; want the build output", got, err)
	}
	if strings.Contains(out, "Removing stale "+installed) {
		t.Errorf("install-local names its own output for removal:\n%s", out)
	}
}

// TestIntegrationInstallLocalRemovesAStaleShadow installs into $HOME/.local/bin
// with a stale $HOME/bin/gt on the shadow list. The stale file must go, and the
// removal must be reported.
func TestIntegrationInstallLocalRemovesAStaleShadow(t *testing.T) {
	t.Parallel()
	home, out := runInstallLocal(t, "bin/gt", ".local/bin")
	if got, err := os.ReadFile(filepath.Join(home, ".local", "bin", "gt")); err != nil || !strings.Contains(string(got), "stub-gt") {
		t.Errorf("installed gt = %q, %v; want the build output", got, err)
	}
	stale := filepath.Join(home, "bin", "gt")
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stale %s: stat = %v, want it removed", stale, err)
	}
	if !strings.Contains(out, "Removing stale "+stale) {
		t.Errorf("install-local does not report removing %s:\n%s", stale, out)
	}
}
