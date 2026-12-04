package mail

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

func TestMatchPattern(t *testing.T) {
	t.Parallel()
	tests := []struct {
		pattern string
		address string
		want    bool
	}{
		// Exact matches
		{"gastown/witness", "gastown/witness", true},
		{"mayor/", "mayor/", true},

		// Wildcard matches
		{"*/witness", "gastown/witness", true},
		{"*/witness", "beads/witness", true},
		{"gastown/*", "gastown/witness", true},
		{"gastown/*", "gastown/refinery", true},
		{"gastown/crew/*", "gastown/crew/max", true},

		// Non-matches
		{"*/witness", "gastown/refinery", false},
		{"gastown/*", "beads/witness", false},
		{"gastown/crew/*", "gastown/polecats/Toast", false},

		// Different path lengths
		{"gastown/*", "gastown/crew/max", false},  // * matches single segment
		{"gastown/*/*", "gastown/crew/max", true}, // Multiple wildcards
		{"*/*", "gastown/witness", true},          // Both wildcards
		{"*/*/*", "gastown/crew/max", true},       // Three-level wildcard
	}

	for _, tt := range tests {
		t.Run(tt.pattern+"_"+tt.address, func(t *testing.T) {
			got := matchPattern(tt.pattern, tt.address)
			if got != tt.want {
				t.Errorf("matchPattern(%q, %q) = %v, want %v", tt.pattern, tt.address, got, tt.want)
			}
		})
	}
}

func TestAgentBeadIDToAddress(t *testing.T) {
	t.Parallel()
	tests := []struct {
		id   string
		want string
	}{
		// Town-level agents (gt- prefix)
		{"gt-deacon", "deacon/"},

		// Town-level agents (hq- prefix)
		{"hq-deacon", "deacon/"},

		// Retired role: a surviving bead keeps no address (gt-rwp7z.5)
		{"gt-mayor", ""},
		{"hq-mayor", ""},

		// Rig singletons
		{"gt-gastown-witness", "gastown/witness"},
		{"gt-gastown-refinery", "gastown/refinery"},
		{"gt-beads-witness", "beads/witness"},

		// Named agents
		{"gt-gastown-crew-max", "gastown/crew/max"},
		{"gt-gastown-polecat-Toast", "gastown/polecats/Toast"},
		{"gt-beads-crew-wolf", "beads/crew/wolf"},

		// Agent with hyphen in name
		{"gt-gastown-crew-max-v2", "gastown/crew/max-v2"},
		{"gt-gastown-polecat-my-agent", "gastown/polecats/my-agent"},

		// Invalid
		{"invalid", ""},
		{"not-gt-prefix", ""},
		{"", ""},
	}

	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			got := AgentBeadIDToAddress(tt.id)
			if got != tt.want {
				t.Errorf("AgentBeadIDToAddress(%q) = %q, want %q", tt.id, got, tt.want)
			}
		})
	}
}

// TestResolverValidateAgentAddressWorkspaceDirs: the workspace fallback
// accepts only agent workspace shapes, not every directory under a rig
// (gt-0lhli).
func TestResolverValidateAgentAddressWorkspaceDirs(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	for _, dir := range []string{
		"gastown/settings",
		"gastown/crew/alice",
		"gastown/polecats/nux",
		"gastown/refinery",
	} {
		if err := os.MkdirAll(filepath.Join(townRoot, dir), 0755); err != nil {
			t.Fatalf("creating %s: %v", dir, err)
		}
	}

	resolver := NewResolver(nil, townRoot)
	tests := []struct {
		address string
		wantErr bool
	}{
		{"gastown/settings", true},
		{"gastown/scripts", true},
		{"gastown/crew/alice", false},
		{"gastown/alice", false},
		{"gastown/polecats/nux", false},
		{"gastown/refinery", false},
	}
	for _, tt := range tests {
		t.Run(tt.address, func(t *testing.T) {
			err := resolver.validateAgentAddress(tt.address)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateAgentAddress(%q) error = %v, wantErr %v", tt.address, err, tt.wantErr)
			}
		})
	}
}

func TestResolverValidateAgentAddressRetiredDogs(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, "deacon", "dogs", "fido"), 0755); err != nil {
		t.Fatalf("creating dog dir: %v", err)
	}

	resolver := NewResolver(nil, townRoot)
	tests := []struct {
		name    string
		address string
		wantErr bool
	}{
		{"kennel dir exists but dogs are retired", "deacon/dogs/fido", true},
		{"dog pool", "deacon/dogs", true},
		{"empty dog name", "deacon/dogs/", true},
		{"nested dog path", "deacon/dogs/fido/extra", true},
		{"dot dog name", "deacon/dogs/.", true},
		{"dotdot dog name", "deacon/dogs/..", true},
		{"unknown deacon subpath", "deacon/foo", true},
		{"unknown mayor subpath", "mayor/foo", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := resolver.validateAgentAddress(tt.address)
			if tt.wantErr && err == nil {
				t.Fatalf("validateAgentAddress(%q) expected error", tt.address)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("validateAgentAddress(%q) unexpected error: %v", tt.address, err)
			}
		})
	}
}

// TestResolverResolve_RetiredMayorAddress covers the stale-config case: a town
// whose config or muscle memory still addresses the retired mayor gets the
// same "unknown recipient" failure any other dead address gets, not a silent
// delivery to a mailbox nothing reads (gt-rwp7z).
//
// The fixture is the production layout, not a bare marker: a live town keeps
// the town-root mayor/ marker AND each rig's <rig>/mayor/rig clone. The clone
// directory is what the workspace fallback would otherwise accept as an agent,
// so the rig-scoped address is only refused if the role decides, not the
// directory.
func TestResolverResolve_RetiredMayorAddress(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	for _, dir := range []string{
		filepath.Join(townRoot, "mayor"),                   // town marker
		filepath.Join(townRoot, "gastown", "mayor", "rig"), // kept clone directory
	} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("creating %s: %v", dir, err)
		}
	}
	resolver := NewResolver(nil, townRoot)

	for _, address := range []string{"mayor/", "gastown/mayor"} {
		t.Run(address, func(t *testing.T) {
			if _, err := resolver.Resolve(address); !errors.Is(err, ErrUnknownRecipient) {
				t.Fatalf("Resolve(%q) = %v, want ErrUnknownRecipient", address, err)
			}
		})
	}
	// The bare name is no address at all: it fails as an unknown name.
	if _, err := resolver.Resolve("mayor"); err == nil {
		t.Fatal("Resolve(\"mayor\") succeeded, want an unknown-name error")
	}
}

func TestResolverResolve_DirectAddresses(t *testing.T) {
	t.Parallel()
	resolver := NewResolver(nil, "")

	tests := []struct {
		name    string
		address string
		want    RecipientType
		wantLen int
	}{
		// Direct agent addresses
		{"direct agent", "gastown/witness", RecipientAgent, 1},
		{"direct crew", "gastown/crew/max", RecipientAgent, 1},
		{"mayor", "mayor/", RecipientAgent, 1},

		// Legacy prefixes (pass-through)
		{"list prefix", "list:oncall", RecipientAgent, 1},
		{"announce prefix", "announce:alerts", RecipientAgent, 1},

		// Explicit type prefixes
		{"queue prefix", "queue:work", RecipientQueue, 1},
		{"channel prefix", "channel:alerts", RecipientChannel, 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolver.Resolve(tt.address)
			if err != nil {
				t.Fatalf("Resolve(%q) error: %v", tt.address, err)
			}
			if len(got) != tt.wantLen {
				t.Errorf("Resolve(%q) returned %d recipients, want %d", tt.address, len(got), tt.wantLen)
			}
			if len(got) > 0 && got[0].Type != tt.want {
				t.Errorf("Resolve(%q)[0].Type = %v, want %v", tt.address, got[0].Type, tt.want)
			}
		})
	}
}

func TestResolverResolve_AtPatterns(t *testing.T) {
	t.Parallel()
	// Without beads, @patterns are passed through for existing router
	resolver := NewResolver(nil, "")

	tests := []struct {
		address string
	}{
		{"@town"},
		{"@witnesses"},
		{"@rig/gastown"},
		{"@overseer"},
	}

	for _, tt := range tests {
		t.Run(tt.address, func(t *testing.T) {
			got, err := resolver.Resolve(tt.address)
			if err != nil {
				t.Fatalf("Resolve(%q) error: %v", tt.address, err)
			}
			if len(got) != 1 {
				t.Errorf("Resolve(%q) returned %d recipients, want 1", tt.address, len(got))
			}
			// Without beads, @patterns pass through unchanged
			if got[0].Address != tt.address {
				t.Errorf("Resolve(%q) = %q, want pass-through", tt.address, got[0].Address)
			}
		})
	}
}

func TestResolverResolve_UnknownName(t *testing.T) {
	t.Parallel()
	resolver := NewResolver(nil, "")

	// A bare name without prefix should fail if not found
	_, err := resolver.Resolve("unknown-name")
	if err == nil {
		t.Error("Resolve(\"unknown-name\") should return error for unknown name")
	}
}

// Regression test for gt-64wh5: cycle detection bypassed through Resolve fallback.
// Before the fix, resolveMemberWithVisited called r.Resolve() for @-prefixed and
// /-containing members, which created a fresh visited map and lost cycle detection.
// Now it calls resolveWithVisited to thread the visited map through all paths.

func TestExpandGroupMembersWithVisited_CycleDetection(t *testing.T) {
	t.Parallel()
	resolver := NewResolver(nil, "")

	t.Run("direct self-cycle is detected", func(t *testing.T) {
		// Group "A" is already in the visited set — expanding it again should return nil
		fields := &beads.GroupFields{
			Name:    "A",
			Members: []string{"gastown/witness"},
		}
		visited := map[string]bool{"A": true}
		got, err := resolver.expandGroupMembersWithVisited(fields, visited)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("expected 0 recipients for cycle, got %d", len(got))
		}
	})

	t.Run("non-cyclic group expands normally", func(t *testing.T) {
		fields := &beads.GroupFields{
			Name:    "ops",
			Members: []string{"gastown/witness", "gastown/refinery"},
		}
		visited := make(map[string]bool)
		got, err := resolver.expandGroupMembersWithVisited(fields, visited)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 2 {
			t.Errorf("expected 2 recipients, got %d", len(got))
		}
		// Verify visited map was updated
		if !visited["ops"] {
			t.Error("expected 'ops' to be marked as visited")
		}
	})

	t.Run("visited map propagates to at-pattern members", func(t *testing.T) {
		// Group with @-prefixed member. Without beads, @patterns pass through,
		// but this verifies the visited map is threaded (not recreated).
		fields := &beads.GroupFields{
			Name:    "team",
			Members: []string{"@town", "gastown/witness"},
		}
		visited := make(map[string]bool)
		got, err := resolver.expandGroupMembersWithVisited(fields, visited)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 2 {
			t.Errorf("expected 2 recipients, got %d", len(got))
		}
		// Verify the group was marked as visited
		if !visited["team"] {
			t.Error("expected 'team' to be marked as visited")
		}
	})

	t.Run("deduplication within group", func(t *testing.T) {
		fields := &beads.GroupFields{
			Name:    "dupes",
			Members: []string{"gastown/witness", "gastown/witness", "gastown/refinery"},
		}
		visited := make(map[string]bool)
		got, err := resolver.expandGroupMembersWithVisited(fields, visited)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 2 {
			t.Errorf("expected 2 deduplicated recipients, got %d", len(got))
		}
	})
}

func TestResolveMemberWithVisited_ThreadsVisitedMap(t *testing.T) {
	t.Parallel()
	resolver := NewResolver(nil, "")

	t.Run("at-pattern member uses shared visited map", func(t *testing.T) {
		// Before fix: r.Resolve("@town") would create fresh visited map.
		// After fix: r.resolveWithVisited("@town", visited) threads the same map.
		// With nil beads, @town passes through — but the visited map is preserved.
		visited := map[string]bool{"some-group": true}
		got, err := resolver.resolveMemberWithVisited("@town", visited)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 || got[0].Address != "@town" {
			t.Errorf("expected [@town], got %v", got)
		}
		// The original visited map should still contain its entries
		if !visited["some-group"] {
			t.Error("visited map was replaced instead of threaded")
		}
	})

	t.Run("slash-containing member uses shared visited map", func(t *testing.T) {
		visited := map[string]bool{"some-group": true}
		got, err := resolver.resolveMemberWithVisited("gastown/witness", visited)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 || got[0].Address != "gastown/witness" {
			t.Errorf("expected [gastown/witness], got %v", got)
		}
		if !visited["some-group"] {
			t.Error("visited map was replaced instead of threaded")
		}
	})
}

func TestResolveWithVisited_ThreadsCycleDetection(t *testing.T) {
	t.Parallel()
	resolver := NewResolver(nil, "")

	t.Run("group prefix threads visited", func(t *testing.T) {
		// group: prefix with nil beads returns error, but visited map is preserved
		visited := map[string]bool{"existing": true}
		_, err := resolver.resolveWithVisited("group:test", visited)
		if err == nil {
			t.Fatal("expected error for group: with nil beads")
		}
		if !visited["existing"] {
			t.Error("visited map was replaced instead of threaded")
		}
	})

	t.Run("at-pattern threads visited", func(t *testing.T) {
		visited := map[string]bool{"existing": true}
		got, err := resolver.resolveWithVisited("@town", visited)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 {
			t.Errorf("expected 1 recipient, got %d", len(got))
		}
		if !visited["existing"] {
			t.Error("visited map was replaced instead of threaded")
		}
	})
}

// agentBeadCallRecorder records the agent-bead reads a resolver makes: a
// A List is an agent-bead list, a Show is an agent-bead lookup. Every other
// client method panics on the nil embedded interface.
type agentBeadCallRecorder struct {
	beads.Client
	calls []string
}

func (r *agentBeadCallRecorder) List(beads.ListOptions) ([]*beads.Issue, error) {
	r.calls = append(r.calls, "List")
	return nil, nil
}

func (r *agentBeadCallRecorder) Show(id string) (*beads.Issue, error) {
	r.calls = append(r.calls, "Show "+id)
	return nil, beads.ErrNotFound
}

// writeIntentRecord writes the empty intent record of the seat rel names.
func writeIntentRecord(t *testing.T, townRoot, rel string) {
	t.Helper()
	path := filepath.Join(townRoot, ".runtime", "agents", rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating %s: %v", rel, err)
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("writing %s: %v", rel, err)
	}
}

// TestAgentBeadRetireSeatNames: a seat address and a seat pattern resolve
// from the intent records with no agent-bead read, and an unknown address is
// refused (gt-frxygz). A nil want means the address must be refused. Without
// the change both expand from agent beads, so the fake records a List and
// every case fails.
func TestAgentBeadRetireSeatNames(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	for _, rel := range []string{"gastown/polecats.slit.json", "beads/witness.json"} {
		writeIntentRecord(t, townRoot, rel)
	}

	for _, tt := range []struct {
		address string
		want    []string
	}{
		{"gastown/polecats/slit", []string{"gastown/polecats/slit"}},
		{"*/witness", []string{"beads/witness"}},
		{"gastown/nobody", nil},
	} {
		t.Run(tt.address, func(t *testing.T) {
			t.Parallel()
			client := &agentBeadCallRecorder{}
			got, err := NewResolver(client, townRoot).Resolve(tt.address)
			var addresses []string
			for _, rec := range got {
				addresses = append(addresses, rec.Address)
			}
			if tt.want == nil && !errors.Is(err, ErrUnknownRecipient) {
				t.Fatalf("Resolve(%q) = %v, want ErrUnknownRecipient", tt.address, err)
			}
			if tt.want != nil && (err != nil || !slices.Equal(addresses, tt.want)) {
				t.Fatalf("Resolve(%q) = %v, %v; want %v", tt.address, addresses, err, tt.want)
			}
			if len(client.calls) != 0 {
				t.Errorf("Resolve(%q) read agent beads: %v", tt.address, client.calls)
			}
		})
	}
}

// TestAgentBeadRetireRecordErrors: a pattern with no town root, and an intent
// record directory that cannot be read, are errors, never a town with no
// seats (gt-frxygz).
func TestAgentBeadRetireRecordErrors(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	path := filepath.Join(townRoot, ".runtime", "agents")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"gastown/witness", "*/witness"} {
		if _, err := NewResolver(nil, townRoot).Resolve(address); err == nil || errors.Is(err, ErrUnknownRecipient) {
			t.Errorf("Resolve(%q) = %v, want a record-read error", address, err)
		}
	}
	if _, err := NewResolver(nil, "").Resolve("*/witness"); err == nil {
		t.Error("Resolve(\"*/witness\") succeeded without a town root")
	}
}
