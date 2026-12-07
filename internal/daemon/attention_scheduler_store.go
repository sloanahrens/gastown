package daemon

import (
	"context"
	"sync"

	"github.com/steveyegge/gastown/internal/attention"
)

// schedulerStoreCollector holds the sling-context stores the last
// scheduled-dispatch pass skipped, which the scheduler.store_unreadable
// collector raises.
type schedulerStoreCollector struct {
	mu      sync.Mutex
	skipped []string
}

// record replaces the skipped stores with one pass's report. A pass that read
// every store reports none, which clears the previous items.
func (c *schedulerStoreCollector) record(skipped []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.skipped = append([]string(nil), skipped...)
}

// collect returns one item per skipped store, or none after a full pass.
func (c *schedulerStoreCollector) collect(context.Context) ([]attention.Item, error) {
	c.mu.Lock()
	skipped := append([]string(nil), c.skipped...)
	c.mu.Unlock()
	return attention.SchedulerStoreItems(skipped), nil
}

// schedulerStoreRecords holds one collector per town: the record has to
// outlive the attentionSources rebuilt every tick, and binding it to the town
// keeps a daemon from reading another town's record.
var schedulerStoreRecords = struct {
	mu     sync.Mutex
	byTown map[string]*schedulerStoreCollector
}{byTown: map[string]*schedulerStoreCollector{}}

// schedulerStoreFor returns townRoot's collector, creating it on first use.
func schedulerStoreFor(townRoot string) *schedulerStoreCollector {
	schedulerStoreRecords.mu.Lock()
	defer schedulerStoreRecords.mu.Unlock()
	c := schedulerStoreRecords.byTown[townRoot]
	if c == nil {
		c = &schedulerStoreCollector{}
		schedulerStoreRecords.byTown[townRoot] = c
	}
	return c
}

// collectSchedulerStore raises the items of the stores the last pass skipped.
func (s *attentionSources) collectSchedulerStore(ctx context.Context) ([]attention.Item, error) {
	if s.schedulerStore == nil {
		return nil, nil
	}
	return s.schedulerStore.collect(ctx)
}
