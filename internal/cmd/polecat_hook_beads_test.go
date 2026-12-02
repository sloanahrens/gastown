package cmd

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// TestPolecatHookBeadsFromFields proves polecatHookBeads answers each seat's
// trimmed hook from the fields it is given, and leaves out a nil answer and a
// blank hook.
func TestPolecatHookBeadsFromFields(t *testing.T) {
	t.Parallel()
	fields := map[string]*beads.AgentFields{
		"agate": {HookBead: "  hq-90m15  "},
		"amber": {HookBead: "   "},
		"onyx":  nil,
	}
	got := polecatHookBeads([]string{"agate", "amber", "onyx", "jade"}, func(name string) *beads.AgentFields {
		return fields[name]
	})
	if len(got) != 1 || got["agate"] != "hq-90m15" {
		t.Fatalf("polecatHookBeads = %v, want only agate -> hq-90m15", got)
	}
}
