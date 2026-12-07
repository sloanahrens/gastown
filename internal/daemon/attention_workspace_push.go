package daemon

import (
	"context"
	"sync"

	"github.com/steveyegge/gastown/internal/attention"
)

// workspacePushCollector raises bd_gateway.workspace_push while the reconcile
// loop's last push failed, and clears it after a push that stores (gt-jpu1s0).
type workspacePushCollector struct {
	mu      sync.Mutex
	lastErr string
}

// record keeps the reconcile loop's own push's error, or none after a push that
// stored. The loop calls it from its own goroutine and collect reads it on the
// heartbeat goroutine, so the field is written and read under the lock.
func (c *workspacePushCollector) record(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.lastErr = err.Error()
		return
	}
	c.lastErr = ""
}

// collect returns the rule's item for the last failed push, and none while the
// last push stored.
func (c *workspacePushCollector) collect(context.Context) ([]attention.Item, error) {
	c.mu.Lock()
	lastErr := c.lastErr
	c.mu.Unlock()
	return attention.WorkspacePushItems(lastErr), nil
}

// collectWorkspacePush runs the workspace-push collector this source holds. A
// nil collector raises nothing and reads no error, as a daemon with no gateway
// configured has it.
func (s *attentionSources) collectWorkspacePush(ctx context.Context) ([]attention.Item, error) {
	if s.workspacePush == nil {
		return nil, nil
	}
	return s.workspacePush.collect(ctx)
}
