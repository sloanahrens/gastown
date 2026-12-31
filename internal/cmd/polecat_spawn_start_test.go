package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
)

// writeStartSessionTown lays out the files startSession reads before the
// session start: the rigs registry, the rig directory it looks up, and the
// accounts file that names the account's config dir.
func writeStartSessionTown(t *testing.T, townRoot, configDir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(townRoot, "gastown"), 0o755); err != nil {
		t.Fatal(err)
	}
	rigs := `{"version":1,"rigs":{"gastown":{"git_url":"https://example.invalid/gastown.git"}}}`
	accounts := fmt.Sprintf(`{"version":1,"default":"work","accounts":{"work":{"config_dir":%q}}}`, configDir)
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"), []byte(rigs), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "accounts.json"), []byte(accounts), 0o644); err != nil {
		t.Fatal(err)
	}
	// claude-haiku is an openshell seat, so a spawn on it starts in a sandbox.
	ts := config.NewTownSettings()
	ts.PolecatPool = &config.PolecatPool{Seats: map[string]config.SeatConfig{"claude-haiku": {Cap: 1, Backend: config.BackendOpenShell, Sandbox: "polecat-default"}}}
	ts.Sandboxes = map[string]config.SandboxProfile{"polecat-default": completeSandbox}
	if err := config.SaveTownSettings(config.TownSettingsPath(townRoot), ts); err != nil {
		t.Fatal(err)
	}
}

// TestStartSessionPassesAccountAgentAndBackendToTheStart drives startSession in
// a temp town with the session start replaced by a seam that records its
// options and returns an error. Nothing after the start runs, and no tmux, git
// or bd process starts.
func TestStartSessionPassesAccountAgentAndBackendToTheStart(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	configDir := filepath.Join(townRoot, "claude-work")
	writeStartSessionTown(t, townRoot, configDir)
	seamErr := errors.New("seam: session start refused")

	var calls int
	var got polecat.SessionStartOptions
	s := &SpawnedPolecatInfo{
		RigName:     "gastown",
		PolecatName: "Toast",
		account:     "work",
		agent:       "claude-haiku",
		townRoot:    townRoot,
		startSeam: func(opts polecat.SessionStartOptions) error {
			calls++
			got = opts
			return seamErr
		},
	}

	_, err := s.startSession()

	if !errors.Is(err, seamErr) {
		t.Fatalf("startSession error = %v, want the seam's error", err)
	}
	if calls != 1 {
		t.Fatalf("session start calls = %d, want 1", calls)
	}
	if got.RuntimeConfigDir != configDir {
		t.Errorf("RuntimeConfigDir = %q, want the account's config dir %q", got.RuntimeConfigDir, configDir)
	}
	if got.Agent != "claude-haiku" {
		t.Errorf("Agent = %q, want the spawn's agent %q", got.Agent, "claude-haiku")
	}
	if got.Backend == nil || got.Backend.Name() != session.BackendOpenShell {
		t.Errorf("Backend = %v, want the openshell backend for the agent's openshell seat", got.Backend)
	}
	if got.Issue != "" {
		t.Errorf("Issue = %q, want empty: the spawn names no bead for the session", got.Issue)
	}
}

// TestStartSessionPassesTaskBead checks that the session start gets the spawn's
// hook bead as its task bead, and an empty one when the spawn has no hook bead.
func TestStartSessionPassesTaskBead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, hookBead, want string }{
		{"hook bead", "gt-task1", "gt-task1"},
		{"no hook bead", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			writeStartSessionTown(t, townRoot, filepath.Join(townRoot, "claude-work"))
			seamErr := errors.New("seam: session start refused")
			var got polecat.SessionStartOptions
			s := &SpawnedPolecatInfo{
				RigName: "gastown", PolecatName: "Toast", account: "work", agent: "claude-haiku",
				townRoot: townRoot, HookBead: tc.hookBead,
				startSeam: func(opts polecat.SessionStartOptions) error {
					got = opts
					return seamErr
				},
			}
			if _, err := s.startSession(); !errors.Is(err, seamErr) {
				t.Fatalf("startSession error = %v, want the seam's error", err)
			}
			if got.TaskBead != tc.want {
				t.Errorf("TaskBead = %q, want %q", got.TaskBead, tc.want)
			}
			if got.Issue != "" {
				t.Errorf("Issue = %q, want empty: the sling has already hooked the bead", got.Issue)
			}
		})
	}
}
