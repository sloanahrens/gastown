package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
)

// birdDirectiveKeys is the sorted keys of items, so a test compares the set, not the order.
func birdDirectiveKeys(items []attention.Item) []string {
	var keys []string
	for _, it := range items {
		keys = append(keys, it.Key)
	}
	slices.Sort(keys)
	return keys
}

func TestBirdDirectiveCollectorNamesStaleBirds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	writeTownFile(t, f.d.config.TownRoot, "mayor/rigs.json", `{"version":1,"rigs":{}}`)
	file := writeTownFile(t, f.d.config.TownRoot, "directives/polecat.md", "# Polecat\nTown rule.\n")
	current := directiveProofHash("# Directive: polecat\n# Source: " + file + "\n\n# Polecat\nTown rule.\n")
	issues := []*beads.Issue{
		{ID: "gt-kite", Assignee: "town/crew/kite", Status: "in_progress", UpdatedAt: "2026-12-24T11:00:00Z", Notes: "Directives: sha256 " + current},
		{ID: "gt-owl", Assignee: "town/crew/owl", Status: "in_progress", UpdatedAt: "2026-12-24T11:00:00Z", Notes: "Directives: sha256 ba9876543210"},
		{ID: "gt-fox", Assignee: "town/crew/fox", Status: "in_progress", UpdatedAt: "2026-12-24T11:00:00Z", Notes: "Directives: sha256 ba9876543210"},
		{ID: "gt-bat", Assignee: "town/crew/bat", Status: "in_progress", Notes: "Directives: sha256 ba9876543210"},
	}
	f.src.holdBeads = func(_ context.Context, rig, label string) ([]*beads.Issue, error) {
		if rig != "gastown" || label != "handoff" {
			t.Errorf("listed %q %q, want gastown handoff", rig, label)
		}
		return issues, nil
	}
	row := collectorFor(t, f.src, attention.KindBirdDirectives)
	items, err := row.collect(context.Background())
	want := []string{"bird-directives:bat:unreadable", "bird-directives:fox", "bird-directives:owl"}
	if err != nil || !slices.Equal(birdDirectiveKeys(items), want) {
		t.Fatalf("collect keys = %v, %v; want %v (kite is current, so no item)", birdDirectiveKeys(items), err, want)
	}
	// An empty list reads no hashes: this town has none, so a hash read would raise an item.
	f.d.config.TownRoot = t.TempDir()
	f.src.holdBeads = func(context.Context, string, string) ([]*beads.Issue, error) { return nil, nil }
	if items, err := row.collect(context.Background()); err != nil || len(items) != 0 {
		t.Errorf("empty list = %+v, %v; want no item", items, err)
	}
}

func TestBirdDirectiveCollectorCannotRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	bird := []*beads.Issue{{ID: "gt-owl", Assignee: "town/crew/owl", Status: "in_progress",
		UpdatedAt: "2026-12-24T11:00:00Z"}}
	check := func(f *attentionFixture, want string) {
		t.Helper()
		items, err := collectorFor(t, f.src, attention.KindBirdDirectives).collect(context.Background())
		if err != nil || len(items) != 1 || items[0].Kind != attention.KindBirdDirectives ||
			items[0].Key != "bird-directives-check" || items[0].Severity != attention.SeverityLow ||
			!strings.Contains(items[0].Summary, "the directive proof check cannot run: "+want) {
			t.Fatalf("items = %+v, %v; want one low bird-directives-check item naming %q", items, err, want)
		}
	}
	f := newAttentionFixture(t, now)
	f.src.holdBeads = func(context.Context, string, string) ([]*beads.Issue, error) { return nil, context.Canceled }
	check(f, "context canceled")
	empty := newAttentionFixture(t, now)
	writeTownFile(t, empty.d.config.TownRoot, "mayor/rigs.json", `{"version":1,"rigs":{}}`)
	empty.src.holdBeads = func(context.Context, string, string) ([]*beads.Issue, error) { return bird, nil }
	check(empty, "no polecat directive renders")
	for _, s := range []*attentionSources{{now: now}, {d: &Daemon{config: DefaultConfig(t.TempDir())}, now: now}} {
		if items, err := collectorFor(t, s, attention.KindBirdDirectives).collect(context.Background()); err != nil || len(items) != 0 {
			t.Errorf("nil source = %+v, %v; want no item", items, err)
		}
	}
}

// TestBirdDirectiveCollectorKeepsBirdsWhileUnrunnable pins the previous bird items beside the check (gt-0r15s5).
func TestBirdDirectiveCollectorKeepsBirdsWhileUnrunnable(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.holdBeads = func(context.Context, string, string) ([]*beads.Issue, error) { return nil, context.Canceled }
	f.src.prev = attention.State{Items: []attention.Item{attention.BirdDirectiveItem("owl"), attention.BirdDirectiveItem("fox")}}
	items, err := collectorFor(t, f.src, attention.KindBirdDirectives).collect(context.Background())
	want := []string{"bird-directives-check", "bird-directives:fox", "bird-directives:owl"}
	if err != nil || !slices.Equal(birdDirectiveKeys(items), want) {
		t.Errorf("collect keys = %v, %v; want %v", birdDirectiveKeys(items), err, want)
	}
}
