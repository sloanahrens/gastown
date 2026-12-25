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
// carrying the six rig cases of scripts/polecat-go-floor_test.sh (gt-dti348.5).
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
