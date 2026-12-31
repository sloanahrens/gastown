package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// admitTownSettings has an openshell seat (deepseek-flash-sandbox) and a tmux
// seat (claude-haiku): one agent with a seat to admit and one without.
const admitTownSettings = `{"type": "town-settings", "version": 1,
  "polecat_pool": {"seats": {"claude-haiku": {"cap": 1},
    "deepseek-flash-sandbox": {"cap": 1, "backend": "openshell", "sandbox": "polecat-default"}}},
  "sandboxes": {"polecat-default": {"gateway": "openshell", "image": "gastown-polecat:dev",
    "policy": "deploy/polecat/policy.yaml", "providers": ["deepseek"], "forgejo_host": "forgejo.internal"}}}`

// writeAdmitTown makes a town under a fresh t.TempDir() whose settings file is body.
func writeAdmitTown(t *testing.T, body string) string {
	t.Helper()
	town := t.TempDir()
	path := config.TownSettingsPath(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return town
}

func TestAdmitSpawnAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, settings, agent, wantErr string // wantErr "" admits the agent
	}{
		{"an openshell seat is admitted", admitTownSettings, "deepseek-flash-sandbox", ""},
		{"an agent with no seat is refused", admitTownSettings, "not-a-seat", "has no openshell seat"},
		{"a seat with no backend is refused", admitTownSettings, "claude-haiku", "has no openshell seat"},
		{"the empty agent is refused", admitTownSettings, "", "has no openshell seat"},
		{"a settings file that is not JSON is refused", "not json", "deepseek-flash-sandbox", "loading town settings"},
		{"a seat naming no sandbox entry is refused", `{"type": "town-settings", "version": 1, "polecat_pool": {"seats": {"deepseek-flash-sandbox": {"cap": 1, "backend": "openshell", "sandbox": "polecat-gone"}}}}`, "deepseek-flash-sandbox", "reading polecat_pool.seats"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := admitSpawnAgent(writeAdmitTown(t, tc.settings), tc.agent)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("admitSpawnAgent(%q) = %v; want admitted", tc.agent, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("admitSpawnAgent(%q) = %v; want an error containing %q", tc.agent, err, tc.wantErr)
			}
		})
	}
}

// An unseated agent stops after the pool decision and before prepare: prepare
// creates nothing, and the seat claim is released once.
func TestSpawnRefusesAnUnseatedAgentBeforePrepare(t *testing.T) {
	t.Parallel()
	var prepared, released int
	s := slingSeatSpawn{
		backpressure: func(string, string, SlingSpawnOptions) error { return nil },
		resolvePool:  func(string, string) (string, string, error) { return "", "", nil },
		admitAgent:   admitSpawnAgent,
		releaseSeat:  func() { released++ },
		prepare: func(string, string, SlingSpawnOptions, slingStores) (*SpawnedPolecatInfo, error) {
			prepared++
			return &SpawnedPolecatInfo{}, nil
		},
	}

	info, err := s.spawn(writeAdmitTown(t, admitTownSettings), "gastown", SlingSpawnOptions{Agent: "claude-haiku"})
	if info != nil || err == nil || !strings.Contains(err.Error(), "has no openshell seat") {
		t.Fatalf("spawn = (%v, %v); want no spawn and a has-no-openshell-seat error", info, err)
	}
	if prepared != 0 {
		t.Fatalf("prepare ran %d times; want 0", prepared)
	}
	if released != 1 {
		t.Fatalf("releaseSeat ran %d times; want 1", released)
	}
}

// The production spawn is wired to the check, not only the fake above.
func TestSpawnRefusesAnUnseatedAgentWiredInTheRealSpawn(t *testing.T) {
	t.Parallel()
	admit := realSlingSeatSpawn(slingStores{}).admitAgent
	if admit == nil {
		t.Fatal("realSlingSeatSpawn leaves admitAgent nil; a spawn would admit every agent")
	}
	if err := admit(writeAdmitTown(t, admitTownSettings), "claude-haiku"); err == nil || !strings.Contains(err.Error(), "has no openshell seat") {
		t.Fatalf("admitAgent(claude-haiku) = %v; want a has-no-openshell-seat error", err)
	}
}
