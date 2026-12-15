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

// workspacePushFailures is the run of failed pushes in a row that raises the item,
// so one missed push that the next heals raises nothing (gt-rm8uvv).
const workspacePushFailures = 2

// workspacePushCollector raises bd_gateway.workspace_push once the reconcile
// loop's last workspacePushFailures pushes failed in a row, and clears it after a
// push that stores (gt-jpu1s0).
type workspacePushCollector struct {
	mu        sync.Mutex
	failures  int
	lastClass string
}

// record counts the reconcile loop's own push's outcome: a failure extends the run
// and keeps its class, and a stored push ends the run. Both fields are guarded by
// mu, since collect reads them on the heartbeat goroutine.
func (c *workspacePushCollector) record(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.failures++
		c.lastClass = workspacePushErrorClass(err)
		return
	}
	c.failures = 0
	c.lastClass = ""
}

// collect returns the rule's item once the run of failed pushes reaches
// workspacePushFailures, with the class of the latest failure, and none before it.
func (c *workspacePushCollector) collect(context.Context) ([]attention.Item, error) {
	c.mu.Lock()
	failures, lastClass := c.failures, c.lastClass
	c.mu.Unlock()
	if failures < workspacePushFailures {
		return nil, nil
	}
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
