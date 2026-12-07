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

// schedulerStoreFor returns the daemon's collector, creating it on first use.
// The record has to outlive the attentionSources rebuilt every tick, and the
// dispatch heartbeat and the attention tick both read it.
func (d *Daemon) schedulerStoreFor() *schedulerStoreCollector {
	d.schedulerStoreMu.Lock()
	defer d.schedulerStoreMu.Unlock()
	if d.schedulerStore == nil {
		d.schedulerStore = &schedulerStoreCollector{}
	}
	return d.schedulerStore
}

// collectSchedulerStore raises the items of the stores the last pass skipped.
func (s *attentionSources) collectSchedulerStore(ctx context.Context) ([]attention.Item, error) {
	if s.schedulerStore == nil {
		return nil, nil
	}
	return s.schedulerStore.collect(ctx)
}
