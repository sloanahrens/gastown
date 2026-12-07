package daemon

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"sync"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/bdgateway"
)

// workspacePushCollector raises bd_gateway.workspace_push while the reconcile
// loop's last push failed, and clears it after a push that stores (gt-jpu1s0).
type workspacePushCollector struct {
	mu        sync.Mutex
	lastClass string
}

// record keeps the class of the reconcile loop's own push's error, or none after
// a push that stored. The loop calls it from its own goroutine and collect reads
// it on the heartbeat goroutine, so the field is written and read under the lock.
func (c *workspacePushCollector) record(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.lastClass = workspacePushErrorClass(err)
		return
	}
	c.lastClass = ""
}

// collect returns the rule's item for the last failed push, and none while the
// last push stored.
func (c *workspacePushCollector) collect(context.Context) ([]attention.Item, error) {
	c.mu.Lock()
	lastClass := c.lastClass
	c.mu.Unlock()
	return attention.WorkspacePushItems(lastClass), nil
}

// workspacePushStatus reads the status from a refusal's "with HTTP <status>".
var workspacePushStatus = regexp.MustCompile(`with HTTP (\d{3})\b`)

// workspacePushErrorClass names a failed push's class: timeout, unreachable, a
// refusal with its status, or unexpected error. The item carries only the class, since the
// error text can hold a path or a response body.
func workspacePushErrorClass(err error) string {
	var ue *url.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ue) && ue.Timeout()):
		return "timeout"
	case errors.Is(err, bdgateway.ErrGatewayRefused):
		if m := workspacePushStatus.FindStringSubmatch(err.Error()); m != nil {
			return "refused with HTTP " + m[1]
		}
		return "refused"
	case errors.As(err, &ue):
		return "unreachable"
	default:
		return "unexpected error"
	}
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
