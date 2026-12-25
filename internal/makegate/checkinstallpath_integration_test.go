//go:build integration

package makegate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestIntegrationCheckInstallPath runs the checkout's check-install-path recipe
// on a stub tree: no output when the install dir wins PATH, and the warning with
// the export line when the install dir is missing or a Homebrew-style gt comes
// first. The child's environment holds PATH alone, so the host's PATH never
// reaches the recipe. Its output is not echoed into a failure.
func TestIntegrationCheckInstallPath(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	// The recipe reads the Makefile; reading it here puts it in go test's cache key.
	makefileText(t, root)
	base := t.TempDir()
	install := filepath.Join(base, "home", ".local", "bin")
	brew := filepath.Join(base, "usr", "local", "bin")
	other := filepath.Join(base, "usr", "bin")
	for _, dir := range []string{install, brew, other} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir stub dir: %v", err)
		}
	}
	for _, dir := range []string{install, brew} {
		if err := os.WriteFile(filepath.Join(dir, "gt"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatalf("write gt stub: %v", err)
		}
	}
	tests := []struct {
		name     string
		path     []string
		resolves string // what the warning says gt resolves to; "" means no warning
	}{
		{"no output when the install dir wins PATH", []string{install, brew, other}, ""},
		{"warns when the install dir is missing from PATH", []string{other}, "nothing in PATH"},
		{"warns when an earlier Homebrew-style gt shadows the install", []string{brew, install, other}, filepath.Join(brew, "gt")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), makeTestTimeout)
			defer cancel()
			cmd := exec.CommandContext(ctx, "make", "-C", root, "--no-print-directory", "check-install-path", "INSTALL_DIR="+install)
			cmd.Env = []string{"PATH=" + childPath(tc.path...)}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("make check-install-path: %v", err)
			}
			if tc.resolves == "" {
				if len(out) != 0 {
					t.Fatal("check-install-path printed output though the install dir wins PATH")
				}
				return
			}
			for _, want := range []string{
				"Warning: gt resolves to " + tc.resolves + ", not " + filepath.Join(install, "gt"),
				`export PATH="` + install + `:$PATH"`,
			} {
				if !strings.Contains(string(out), want) {
					t.Errorf("check-install-path output lacks %q", want)
				}
			}
		})
	}
}
