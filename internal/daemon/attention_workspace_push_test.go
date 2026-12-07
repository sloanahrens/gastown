package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/bdgateway"
	"github.com/steveyegge/gastown/internal/config"
)

// awaitIdle waits until the reconcile loop has finished its last push and is
// waiting on its tick again, so that push's outcome is recorded before the
// collector is read.
func awaitIdle(t *testing.T, clk *clockwork.FakeClock) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), workspaceHangGuard)
	defer cancel()
	if err := clk.BlockUntilContext(ctx, 1); err != nil {
		t.Fatalf("the reconcile is not waiting on the clock: %v", err)
	}
}

// TestWorkspacePushReconcile drives the reconcile loop through a failed push
// and the good push that follows it: each push's outcome is what the collector
// reads, so removing the loop's record() leaves the failure unraised.
func TestWorkspacePushReconcile(t *testing.T) {
	t.Parallel()
	clk := newFixedClock()
	pusher := &fakeWorkspacePusher{
		calls: make(chan int, 10),
		fail: func(call int) error {
			if call == 1 {
				return errors.New("bd gateway refused the workspace push")
			}
			return nil
		},
	}
	logs := &lockedBuffer{}
	d := newWorkspaceDaemon(t, gatewayEnv(), clk, pusher, logs, nil)
	if !d.startWorkspaceReconcile() {
		t.Fatal("startWorkspaceReconcile() = false with a gateway named, want true")
	}
	if got := awaitPush(t, pusher.calls); got != 1 {
		t.Fatalf("push = call %d, want 1", got)
	}
	awaitIdle(t, clk)
	items, err := d.workspaceDrift.push.collect(context.Background())
	if err != nil || len(items) != 1 || items[0].Kind != attention.KindBDGatewayWorkspacePush {
		t.Fatalf("after a failed push: items %+v, err %v; want one workspace-push item", items, err)
	}
	advanceToTick(t, clk, config.DefaultWorkspaceReconcileInterval)
	if got := awaitPush(t, pusher.calls); got != 2 {
		t.Fatalf("push = call %d, want 2", got)
	}
	awaitIdle(t, clk)
	items, err = d.workspaceDrift.push.collect(context.Background())
	if err != nil || len(items) != 0 {
		t.Fatalf("after a good push: items %+v, err %v; want none", items, err)
	}
}

// TestWorkspacePushWiring: the source holds no collector with no gateway
// configured, and with one it holds the Daemon's collector, whose queue entry
// raises the loop's last failure and clears it after a good push.
func TestWorkspacePushWiring(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, refusalsTick)
	f.d.getenv = func(string) string { return "" }
	f.d.workspaceDrift = newWorkspaceDriftCheck()
	none := f.d.attentionSources(refusalsTick)
	if none.workspacePush != nil {
		t.Fatalf("no gateway: workspacePush = %v, want nil", none.workspacePush)
	}
	if items, err := none.collectWorkspacePush(context.Background()); err != nil || len(items) != 0 {
		t.Fatalf("no gateway: items %+v, err %v; want none", items, err)
	}

	f.d.getenv = func(key string) string {
		if key == bdgateway.WorkspaceURLEnv {
			return "http://gateway.test"
		}
		return ""
	}
	s := f.d.attentionSources(refusalsTick)
	if s.workspacePush != &f.d.workspaceDrift.push {
		t.Fatalf("sources do not hold the Daemon's collector")
	}
	// The queue's own tick runs the collector's entry, so a missing
	// collectors() row leaves the failure unraised here.
	f.src.workspacePush = s.workspacePush
	f.d.workspaceDrift.push.record(errors.New("bd gateway refused the workspace push"))
	if _, ok := attention.Find(f.tick(t, refusalsTick), attention.RuleBDGatewayWorkspacePush); !ok {
		t.Fatal("a failed push raised no bd_gateway.workspace_push item")
	}
	f.d.workspaceDrift.push.record(nil)
	if _, ok := attention.Find(f.tick(t, refusalsTick.Add(time.Minute)), attention.RuleBDGatewayWorkspacePush); ok {
		t.Fatal("a good push left the bd_gateway.workspace_push item standing")
	}
}
