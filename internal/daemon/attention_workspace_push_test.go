package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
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

// TestWorkspacePushReconcile drives the reconcile loop through two failed pushes
// and the good push that follows them: each push's outcome is what the collector
// reads, so removing the loop's record() leaves the failures unraised.
func TestWorkspacePushReconcile(t *testing.T) {
	t.Parallel()
	clk := newFixedClock()
	pusher := &fakeWorkspacePusher{
		calls: make(chan int, 10),
		fail: func(call int) error {
			if call <= 2 {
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
	if err != nil || len(items) != 0 {
		t.Fatalf("after one failed push: items %+v, err %v; want none", items, err)
	}
	advanceToTick(t, clk, config.DefaultWorkspaceReconcileInterval)
	if got := awaitPush(t, pusher.calls); got != 2 {
		t.Fatalf("push = call %d, want 2", got)
	}
	awaitIdle(t, clk)
	items, err = d.workspaceDrift.push.collect(context.Background())
	if err != nil || len(items) != 1 || items[0].Kind != attention.KindBDGatewayWorkspacePush {
		t.Fatalf("after two failed pushes: items %+v, err %v; want one workspace-push item", items, err)
	}
	advanceToTick(t, clk, config.DefaultWorkspaceReconcileInterval)
	if got := awaitPush(t, pusher.calls); got != 3 {
		t.Fatalf("push = call %d, want 3", got)
	}
	awaitIdle(t, clk)
	items, err = d.workspaceDrift.push.collect(context.Background())
	if err != nil || len(items) != 0 {
		t.Fatalf("after a good push: items %+v, err %v; want none", items, err)
	}
}

// TestWorkspacePushCount drives the reconcile loop through runs of pushes and reads
// the collector after each one: the item rises at the second failure in a row, and
// a stored push or a success ends the run.
func TestWorkspacePushCount(t *testing.T) {
	t.Parallel()
	failed := errors.New("bd gateway refused the workspace push")
	refused := fmt.Errorf("%w with HTTP 503, so the workspace was not stored", bdgateway.ErrGatewayRefused)
	const raised = "bd gateway: workspace push failed: refused with HTTP 503"
	for _, tc := range []struct {
		name   string
		pushes []error  // each push's outcome in order; nil stores
		items  []string // the item's summary after each push; "" for none
	}{
		{"one failure then a stored push", []error{failed, nil}, []string{"", ""}},
		{"two failures in a row", []error{failed, refused}, []string{"", raised}},
		{"two failures then a stored push", []error{failed, refused, nil}, []string{"", raised, ""}},
		{"a failure, a success, a failure", []error{failed, nil, failed}, []string{"", "", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := newFixedClock()
			pusher := &fakeWorkspacePusher{
				calls: make(chan int, len(tc.pushes)),
				fail:  func(call int) error { return tc.pushes[call-1] },
			}
			d := newWorkspaceDaemon(t, gatewayEnv(), clk, pusher, &lockedBuffer{}, nil)
			d.startWorkspaceReconcile()
			for i, want := range tc.items {
				if i > 0 {
					advanceToTick(t, clk, config.DefaultWorkspaceReconcileInterval)
				}
				if got := awaitPush(t, pusher.calls); got != i+1 {
					t.Fatalf("push = call %d, want %d", got, i+1)
				}
				awaitIdle(t, clk)
				items, err := d.workspaceDrift.push.collect(context.Background())
				summary := ""
				if len(items) == 1 {
					summary = items[0].Summary
				}
				if err != nil || summary != want {
					t.Fatalf("after push %d: summary %q, err %v; want %q", i+1, summary, err, want)
				}
			}
		})
	}
}

// TestWorkspacePushWiring: the source holds no collector with no gateway
// configured, and with one it holds the Daemon's collector, whose queue entry
// raises the loop's second failure in a row and clears it after a good push.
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
	failed := errors.New("bd gateway refused the workspace push")
	f.d.workspaceDrift.push.record(failed)
	if _, ok := attention.Find(f.tick(t, refusalsTick), attention.RuleBDGatewayWorkspacePush); ok {
		t.Fatal("one failed push raised a bd_gateway.workspace_push item")
	}
	f.d.workspaceDrift.push.record(failed)
	if _, ok := attention.Find(f.tick(t, refusalsTick.Add(time.Minute)), attention.RuleBDGatewayWorkspacePush); !ok {
		t.Fatal("two failed pushes in a row raised no bd_gateway.workspace_push item")
	}
	f.d.workspaceDrift.push.record(nil)
	if _, ok := attention.Find(f.tick(t, refusalsTick.Add(2*time.Minute)), attention.RuleBDGatewayWorkspacePush); ok {
		t.Fatal("a good push left the bd_gateway.workspace_push item standing")
	}
}

// TestWorkspacePushShutdown: a push that shutdown cancels records no outcome, so
// the collector reads what it read before it. Each row runs the loop itself.
func TestWorkspacePushShutdown(t *testing.T) {
	t.Parallel()
	failed := errors.New("bd gateway refused the workspace push")
	for _, tc := range []struct {
		name   string
		before []error // the pushes before the canceled one, in order
		item   bool    // whether the collector holds the item going in
	}{
		{"after one failed push", []error{failed}, false},
		{"after two failed pushes", []error{failed, failed}, true},
		{"after a good push", []error{nil}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := newFixedClock()
			shutdown, stop := context.WithCancel(context.Background())
			defer stop()
			drift := newWorkspaceDriftCheck()
			calls := 0
			push := func(ctx context.Context, _ string) (string, error) {
				calls++
				if calls > len(tc.before) {
					// The push after the last of tc.before is the one shutdown cancels.
					stop()
					return "", ctx.Err()
				}
				return "sha", tc.before[calls-1]
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				runWorkspaceReconcile(shutdown, clk, func() time.Duration { return config.DefaultWorkspaceReconcileInterval }, push, nil, "/town", t.Logf, drift)
			}()
			awaitIdle(t, clk)
			for i := 1; i < len(tc.before); i++ {
				advanceToTick(t, clk, config.DefaultWorkspaceReconcileInterval)
				awaitIdle(t, clk)
			}
			before, _ := drift.push.collect(context.Background())
			if (len(before) == 1) != tc.item {
				t.Fatalf("before the canceled push: items %+v, want the item %v", before, tc.item)
			}
			advanceToTick(t, clk, config.DefaultWorkspaceReconcileInterval)
			hang, cancel := context.WithTimeout(context.Background(), workspaceHangGuard)
			defer cancel()
			select {
			case <-done:
			case <-hang.Done():
				t.Fatalf("the reconcile loop did not end within %s of shutdown", workspaceHangGuard)
			}
			if want := len(tc.before) + 1; calls != want {
				t.Fatalf("pushes = %d, want %d: the shutdown push was not sent", calls, want)
			}
			after, err := drift.push.collect(context.Background())
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Fatalf("after the canceled push: items %+v, err %v; want the items before it, %+v", after, err, before)
			}
		})
	}
}

// TestWorkspacePushErrorClass: the item is the fixed summary and the class. The
// "other" row's error holds a path, which the exact summary rules out.
func TestWorkspacePushErrorClass(t *testing.T) {
	t.Parallel()
	const gateway = "http://gateway.test/v1/workspace"
	for _, tc := range []struct {
		name  string
		err   error
		class string
	}{
		{"refused", fmt.Errorf("%w with HTTP 503, so the workspace was not stored", bdgateway.ErrGatewayRefused), "refused with HTTP 503"},
		{"timeout", &url.Error{Op: "PUT", URL: gateway, Err: context.DeadlineExceeded}, "timeout"},
		{"unreachable", &url.Error{Op: "PUT", URL: gateway, Err: errors.New("connect: connection refused")}, "unreachable"},
		{"other", errors.New("read /sandbox/town/.beads/secret: permission denied"), "unexpected error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := &workspacePushCollector{}
			c.record(tc.err)
			c.record(tc.err)
			items, err := c.collect(context.Background())
			want := "bd gateway: workspace push failed: " + tc.class
			if err != nil || len(items) != 1 || items[0].Summary != want {
				t.Fatalf("items %+v, err %v; want one item with summary %q", items, err, want)
			}
		})
	}
}
