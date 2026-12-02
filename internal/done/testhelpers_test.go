package done

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/role"
	"github.com/steveyegge/gastown/internal/session"
)

// doneTestRegistry maps the rig prefixes the session-retirement tests use.
func doneTestRegistry() *session.PrefixRegistry {
	registry := session.NewPrefixRegistry()
	registry.Register("gt", "gastown")
	registry.Register("do", "coder_dotfiles")
	registry.Register("mr", "myrig")
	return registry
}

// doneFakeCleanupUpdater counts the agent-bead writes a run makes. The cleanup
// self-report writes the seat's intent record instead, so a test that passes
// this fake on the run pins that no Update arrives from it.
type doneFakeCleanupUpdater struct {
	beads.Client
	calls int
}

// Update records an agent-bead write the cleanup self-report no longer makes.
func (f *doneFakeCleanupUpdater) Update(string, beads.UpdateOptions) error {
	f.calls++
	return nil
}

// detectFromEnv is a Detect standing in for the CLI layer's role detection:
// it reads GT_ROLE/GT_RIG/GT_POLECAT and reports the role as unnamed when
// GT_ROLE names nothing.
func detectFromEnv(cwd, townRoot string, getenv func(string) string) (Agent, string, bool) {
	parsed, rig, name := role.Parse(getenv("GT_ROLE"))
	if rig == "" {
		rig = getenv("GT_RIG")
	}
	if name == "" {
		name = getenv("GT_POLECAT")
	}
	agent := Agent{Role: parsed, Rig: rig, Polecat: name, TownRoot: townRoot, WorkDir: cwd}
	if parsed == role.Unknown {
		return agent, "", false
	}
	return agent, agent.Actor(), true
}

// cleanupStatusRun is a run whose only facts the cleanup-status self-report
// reads: the branch it names, and the polecat seat whose intent record it
// writes. The town is a temporary one, so the record lands in a directory the
// test owns.
func cleanupStatusRun(t *testing.T) *doneRun {
	t.Helper()
	return &doneRun{
		branch:      "polecat/jasper/gt-624w+xyz",
		townRoot:    t.TempDir(),
		rigName:     "gastown",
		polecatName: "jasper",
		agent:       Agent{Role: role.Polecat, Rig: "gastown", Polecat: "jasper"},
		warn:        func(string, ...any) {},
	}
}
