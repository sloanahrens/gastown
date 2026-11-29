package daemon

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/patrolscan"
)

// TestStaleHookOfferable pins the records a stale-hook clear may be offered
// (gt-glpyp7): a spawning record whose spawn grace has passed, one updated at
// exactly the grace, a working record, and a non-spawning record carrying no
// timestamp, which no sling is starting.
func TestStaleHookOfferable(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		rec  patrolscan.AgentRecord
	}{
		{"spawning past the grace", patrolscan.AgentRecord{State: patrolscan.SpawningAgentState, HookBead: "gt-work", UpdatedAt: now.Add(-2 * polecatSpawnGrace)}},
		{"spawning at exactly the grace", patrolscan.AgentRecord{State: patrolscan.SpawningAgentState, HookBead: "gt-work", UpdatedAt: now.Add(-polecatSpawnGrace)}},
		{"working", patrolscan.AgentRecord{State: "working", HookBead: "gt-work", UpdatedAt: now}},
		{"non-spawning without a timestamp", patrolscan.AgentRecord{State: "paused", HookBead: "gt-work"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !staleHookOfferable(tc.rec, now) {
				t.Errorf("staleHookOfferable(%+v) = false, want true", tc.rec)
			}
		})
	}
}

// TestStaleHookNotOffered pins the records a stale-hook clear must leave alone
// (gt-glpyp7): one holding no hook or only whitespace, a spawning record still
// inside its spawn grace, and a spawning record with no timestamp to date it.
func TestStaleHookNotOffered(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		rec  patrolscan.AgentRecord
	}{
		{"no hook", patrolscan.AgentRecord{State: "working", UpdatedAt: now}},
		{"whitespace hook", patrolscan.AgentRecord{State: "working", HookBead: " \t ", UpdatedAt: now}},
		{"spawning inside the grace", patrolscan.AgentRecord{State: patrolscan.SpawningAgentState, HookBead: "gt-work", UpdatedAt: now.Add(-time.Minute)}},
		{"spawning without a timestamp", patrolscan.AgentRecord{State: patrolscan.SpawningAgentState, HookBead: "gt-work"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if staleHookOfferable(tc.rec, now) {
				t.Errorf("staleHookOfferable(%+v) = true, want false", tc.rec)
			}
		})
	}
}
