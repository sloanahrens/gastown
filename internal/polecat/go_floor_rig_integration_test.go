//go:build integration

package polecat

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// TestIntegrationGoFloorRig runs deploy/polecat/go-floor.sh rig over go.mod files in a temp dir,
// carrying the six rig cases of the ported shell test (gt-dti348.5).
func TestIntegrationGoFloorRig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mods := map[string]string{"a.mod": "module a\n\ngo 1.9\n", "b.mod": "module b\n\ngo 1.27\n",
		"c.mod": "module c\n\ngo 1.26.2\n", "nogo.mod": "module d\n"}
	for name, body := range mods {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(modroot.Root(t), "deploy", "polecat", "go-floor.sh")
	// The child runs this script; reading it here puts it in go test's cache key.
	if _, err := os.ReadFile(script); err != nil {
		t.Fatalf("read %s: %v", script, err)
	}
	tests := []struct {
		name              string
		files             []string
		status            int
		out, errSubstring string
	}{
		{"highest by version order, not text order", []string{"a.mod", "b.mod"}, 0, "1.27", ""},
		{"highest of three files", []string{"a.mod", "b.mod", "c.mod"}, 0, "1.27", ""},
		{"a single file", []string{"c.mod"}, 0, "1.26.2", ""},
		{"files that name no go line", []string{"nogo.mod"}, 2, "", "no go line"},
		{"a missing file", []string{"absent.mod"}, 2, "", ""},
		{"no file", nil, 2, "", "needs at least one go.mod"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			args := []string{script, "rig"}
			for _, f := range tt.files {
				args = append(args, filepath.Join(dir, f))
			}
			cmd := exec.Command("bash", args...)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			status := 0
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				status = exitErr.ExitCode()
			} else if err != nil {
				t.Fatalf("running %s: %v", script, err)
			}
			if got := strings.TrimSuffix(stdout.String(), "\n"); status != tt.status || got != tt.out {
				t.Errorf("go-floor rig %v = status %d stdout %q, want %d %q (stderr: %s)",
					tt.files, status, got, tt.status, tt.out, stderr.String())
			}
			if tt.errSubstring != "" && !strings.Contains(stderr.String(), tt.errSubstring) {
				t.Errorf("go-floor rig %v stderr %q lacks %q", tt.files, stderr.String(), tt.errSubstring)
			}
		})
	}
}

// TestIntegrationGoFloorCheck runs deploy/polecat/go-floor.sh check against
// stub GO_BIN scripts in a temp dir, plus the usage case.
func TestIntegrationGoFloorCheck(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, v := range []string{"1.26.2", "1.27", "1.27.1"} {
		if err := os.WriteFile(filepath.Join(dir, "go-"+v), []byte("#!/bin/sh\necho go"+v+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(modroot.Root(t), "deploy", "polecat", "go-floor.sh")
	if _, err := os.ReadFile(script); err != nil {
		t.Fatalf("read %s: %v", script, err)
	}
	tests := []struct {
		name, goVersion string
		args            []string
		status          int
		errSubstring    string
	}{
		{"refuses an image Go below the floor", "1.26.2", []string{"check", "1.27"}, 1, "image Go 1.26.2 is below GO_FLOOR 1.27"},
		{"accepts an image Go above the floor", "1.27.1", []string{"check", "1.27"}, 0, ""},
		{"accepts an image Go equal to the floor", "1.27", []string{"check", "1.27"}, 0, ""},
		{"refuses a floor patch release the image Go lacks", "1.27", []string{"check", "1.27.1"}, 1, "below GO_FLOOR 1.27.1"},
		{"compares versions numerically (1.9 is below 1.27)", "1.27.1", []string{"check", "1.9"}, 0, ""},
		{"refuses an empty floor", "1.27.1", []string{"check", ""}, 2, "GO_FLOOR is empty"},
		{"needs a floor argument", "1.27.1", []string{"check"}, 2, "GO_FLOOR is empty"},
		{"no mode prints usage and exits 2", "", nil, 2, "usage: go-floor.sh"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			childEnv := []string{"PATH=" + os.Getenv("PATH")}
			if tt.goVersion != "" {
				childEnv = append(childEnv, "GO_BIN="+filepath.Join(dir, "go-"+tt.goVersion))
			}
			cmd := exec.Command("bash", append([]string{script}, tt.args...)...)
			cmd.Env = childEnv
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if err != nil && !errors.As(err, new(*exec.ExitError)) {
				t.Fatalf("running %s: %v", script, err)
			}
			if status := cmd.ProcessState.ExitCode(); status != tt.status || stdout.String() != "" {
				t.Errorf("go-floor check %v = status %d stdout %q, want %d \"\" (stderr: %s)",
					tt.args, status, stdout.String(), tt.status, stderr.String())
			}
			if tt.errSubstring != "" && !strings.Contains(stderr.String(), tt.errSubstring) {
				t.Errorf("go-floor check %v stderr %q lacks %q", tt.args, stderr.String(), tt.errSubstring)
			}
		})
	}
}
