package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
)

// TestSchedulerStorePasses: a pass that skipped a store raises its medium
// scheduler-store-unreadable item, and the next full pass clears it.
func TestSchedulerStorePasses(t *testing.T) {
	t.Parallel()

	c := &schedulerStoreCollector{}
	c.record([]string{"/town/alpha/.beads"})

	items, err := c.collect(context.Background())
	if err != nil {
		t.Fatalf("collect after a skipped pass: %v", err)
	}
	if len(items) != 1 || items[0].Kind != attention.KindSchedulerStoreUnreadable ||
		items[0].Key != attention.RuleSchedulerStoreUnreadable+":/town/alpha/.beads" ||
		items[0].Severity != attention.SeverityMedium {
		t.Fatalf("items after a skipped pass = %+v, want one medium %q item for the store",
			items, attention.KindSchedulerStoreUnreadable)
	}

	c.record(nil)
	items, err = c.collect(context.Background())
	if err != nil || len(items) != 0 {
		t.Fatalf("after a full pass: items %+v, err %v; want none", items, err)
	}
}

// TestSchedulerStoreFailedPassKeepsItems: a dispatch pass that fails outright
// records nothing, so the stores the previous pass skipped stay raised.
func TestSchedulerStoreFailedPassKeepsItems(t *testing.T) {
	t.Parallel()

	f := newAttentionFixture(t, refusalsTick)
	f.d.schedulerDeps = schedulerDepsForTest()
	const skipped = "/town/alpha/.beads"
	schedulerStoreFor(f.d.config.TownRoot).record([]string{skipped})

	// A malformed scheduler state fails the pass inside planning, before it
	// reads any store: the unit tier's way to make Run return an error.
	runtimeDir := filepath.Join(f.d.config.TownRoot, ".runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "scheduler-state.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.d.dispatchScheduledWork(t.Context())

	s := f.d.attentionSources(refusalsTick)
	var collect func(context.Context) ([]attention.Item, error)
	for _, c := range s.collectors() {
		if c.kind == attention.KindSchedulerStoreUnreadable {
			collect = c.collect
		}
	}
	if collect == nil {
		t.Fatalf("the collector set does not raise %q", attention.KindSchedulerStoreUnreadable)
	}
	items, err := collect(t.Context())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(items) != 1 || items[0].Key != attention.RuleSchedulerStoreUnreadable+":"+skipped {
		t.Fatalf("items = %+v, want the previous pass's skipped store kept", items)
	}
}
