package squashrehearsal

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestSquashRehearseBDOpen: openBD binds bd to a new scratch workspace, and
// refuses a config, target or workspace it cannot use without writing anything.
func TestSquashRehearseBDOpen(t *testing.T) {
	t.Parallel()
	const bdPath = "/usr/bin/bd"
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	target := Target{Addr: "127.0.0.1:4406", Database: "rehearsal_1", Token: "abcdefgh"}
	cases := []struct {
		name     string
		mutate   func(t *testing.T, c *Config)
		wantErr  string
		existing bool
	}{
		{name: "binds the scratch workspace"},
		{name: "empty bd program", mutate: func(_ *testing.T, c *Config) { c.BD = "" }, wantErr: "bd program is empty"},
		{name: "empty workspace", mutate: func(_ *testing.T, c *Config) { c.BDWorkspace = "" }, wantErr: "bd workspace is empty"},
		{name: "address without a port", mutate: func(_ *testing.T, c *Config) { c.Target.Addr = "127.0.0.1" }, wantErr: "missing port in address"},
		{name: "live port", mutate: func(_ *testing.T, c *Config) { c.Target.Addr = "127.0.0.1:3307" }, wantErr: "is the live server's port"},
		{name: "existing workspace directory", mutate: func(t *testing.T, c *Config) { c.BDWorkspace = t.TempDir() }, wantErr: "create workspace directory", existing: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := Config{Target: target, BD: bdPath, BDWorkspace: filepath.Join(t.TempDir(), "ws")}
			if tc.mutate != nil {
				tc.mutate(t, &c)
			}
			var programPath string
			env := Env{Clock: fixedClock{now: now}, BDProgram: func(path string) BDRunner {
				programPath = path
				return func(context.Context, []string, string, ...string) ([]byte, error) {
					return []byte("opened"), nil
				}
			}}
			bd, err := openBD(c, env)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("openBD() = %v, want an error containing %q", err, tc.wantErr)
				}
				if c.BDWorkspace != "" {
					if _, statErr := os.Stat(c.BDWorkspace); !tc.existing && !errors.Is(statErr, fs.ErrNotExist) {
						t.Fatalf("refused openBD created %s, want nothing written", c.BDWorkspace)
					}
					if _, statErr := os.Stat(filepath.Join(c.BDWorkspace, ".beads")); !errors.Is(statErr, fs.ErrNotExist) {
						t.Fatalf("refused openBD wrote .beads under %s, want nothing written", c.BDWorkspace)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("openBD() = %v, want nil", err)
			}
			out, runErr := bd.Run(t.Context(), bd.Env, bd.Dir, "sql", "SHOW DATABASES")
			if runErr != nil || string(out) != "opened" || programPath != bdPath {
				t.Fatalf("bd.Run = %q, %v from program %q, want the configured program's output", out, runErr, programPath)
			}
			if bd.Dir != c.BDWorkspace || !bd.Now().Equal(now) {
				t.Fatalf("bd.Dir %q and bd.Now() %v, want %q and %v", bd.Dir, bd.Now(), c.BDWorkspace, now)
			}
			for _, want := range []string{
				"HOME=" + c.BDWorkspace,
				"BEADS_DIR=" + filepath.Join(c.BDWorkspace, ".beads"),
				"BEADS_DOLT_SERVER_HOST=127.0.0.1",
				"BEADS_DOLT_SERVER_PORT=4406",
				"BEADS_DOLT_SERVER_DATABASE=rehearsal_1",
			} {
				if !slices.Contains(bd.Env, want) {
					t.Fatalf("bd.Env is missing %q", want)
				}
			}
			beads := filepath.Join(c.BDWorkspace, ".beads")
			for name, want := range map[string]string{
				"metadata.json": `"dolt_database":"rehearsal_1"`,
				"config.yaml":   "dolt.auto-start: false",
			} {
				if got, readErr := os.ReadFile(filepath.Join(beads, name)); readErr != nil || !strings.Contains(string(got), want) {
					t.Fatalf("%s = %q, %v; want it to contain %q", name, got, readErr, want)
				}
			}
		})
	}
}
